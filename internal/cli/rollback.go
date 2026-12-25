package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/madelinecameron/houseparty/internal/connect"
	"github.com/madelinecameron/houseparty/internal/deploy"
	"github.com/madelinecameron/houseparty/internal/health"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/ui"
)

// DefaultHealthWithin is how long a deploy with rollback waits for the
// service to pass its health check; DefaultHealthEvery is the pause between
// attempts.
const (
	DefaultHealthWithin = 60 * time.Second
	DefaultHealthEvery  = 3 * time.Second
)

func (ctx *Context) healthWithin() time.Duration {
	if ctx.HealthWithin > 0 {
		return ctx.HealthWithin
	}
	return DefaultHealthWithin
}

func (ctx *Context) healthEvery() time.Duration {
	if ctx.HealthEvery > 0 {
		return ctx.HealthEvery
	}
	return DefaultHealthEvery
}

// readPrevious returns what the service runs before the deploy, or "" with a
// warning when that cannot be read. An empty answer only means a failed
// health check has nothing to roll back to; the deploy still goes ahead.
func (ctx *Context) readPrevious(svc *registry.Service) string {
	cmd, err := deploy.PreviousCommand(svc)
	if err == nil {
		var out string
		if out, err = ctx.onBox(svc, cmd); err == nil {
			var prev string
			if prev, err = deploy.ParsePrevious(svc, out); err == nil {
				if prev == "" {
					fmt.Fprintln(ctx.Err, ui.Warn(svc.Name+" has no previous revision on the box; a failed health check cannot roll back"))
				}
				return prev
			}
		}
	}
	fmt.Fprintln(ctx.Err, ui.Warn("could not read what "+svc.Name+" runs now, so it cannot roll back: "+err.Error()))
	return ""
}

// replacesDependencies is a compose deploy of one deploy.service: its `up`
// also recreates the dependencies whose image changed.
func replacesDependencies(svc *registry.Service) bool {
	return svc.Deploy.Method == "compose" && svc.Deploy.Service != ""
}

// readImages reads the image id of every service of the compose project.
func (ctx *Context) readImages(svc *registry.Service) (map[string]string, error) {
	out, err := ctx.onBox(svc, deploy.ImagesCommand(svc))
	if err != nil {
		return nil, err
	}
	return deploy.ParseImages(svc, out)
}

// readImagesBefore reads every service's image id before a deploy of one
// compose service, or returns nil with a warning when it cannot.
func (ctx *Context) readImagesBefore(svc *registry.Service) map[string]string {
	images, err := ctx.readImages(svc)
	if err != nil {
		fmt.Fprintln(ctx.Err, ui.Warn("could not read the images of "+svc.Name+"'s compose project, so a rollback puts back "+svc.Deploy.Service+" alone: "+err.Error()))
	}
	return images
}

// withReplaced adds to previous the services the deploy replaced besides
// the named one (deploy.ReplacedTarget), read again right after the deploy.
// When that read fails, previous stays the named service alone.
func (ctx *Context) withReplaced(svc *registry.Service, previous string, before map[string]string) string {
	if previous == "" || before == nil {
		return previous
	}
	after, err := ctx.readImages(svc)
	if err != nil {
		fmt.Fprintln(ctx.Err, ui.Warn("could not read which services the deploy of "+svc.Name+" replaced, so a rollback puts back "+svc.Deploy.Service+" alone: "+err.Error()))
		return previous
	}
	return deploy.ReplacedTarget(svc, previous, before, after)
}

// onBox runs argv on the service's box and returns its stdout.
func (ctx *Context) onBox(svc *registry.Service, argv []string) (string, error) {
	command, err := ctx.boxCommand(svc, argv)
	if err != nil {
		return "", err
	}
	return output(command)
}

func (ctx *Context) boxCommand(svc *registry.Service, argv []string) ([]string, error) {
	if ctx.onBoxHost {
		return argv, nil
	}
	plan, err := connect.Build(svc, connect.Options{
		DefaultUser: ctx.Cfg.DefaultSSHUser,
		Tailnet:     ctx.Cfg.Tailnet,
		Command:     argv,
	})
	if err != nil {
		return nil, err
	}
	return plan.Argv, nil
}

// healthRunner runs health.cmd on the box for a service reached by a shell,
// and on this machine otherwise.
func (ctx *Context) healthRunner(svc *registry.Service) health.Runner {
	return func(cmd string) error {
		if svc.Shellable() {
			_, err := ctx.onBox(svc, []string{"sh", "-c", cmd})
			return err
		}
		c := exec.Command("sh", "-c", cmd)
		c.Env = os.Environ()
		if out, err := c.CombinedOutput(); err != nil {
			return fmt.Errorf("%w: %s", err, out)
		}
		return nil
	}
}

func (ctx *Context) waitHealthy(svc *registry.Service) error {
	return health.Wait(context.Background(), svc.Health, ctx.healthRunner(svc), ctx.healthWithin(), ctx.healthEvery())
}

// checkOrRollBack runs after every deploy attempt of a service with
// rollback, including one whose command failed: a compose `up` that stops on
// a failed one-shot gate has already changed the box. If the service passes
// its health check, the deploy's own result stands. Otherwise it redeploys
// previous and returns the failure, what it rolled back to, and whether the
// rollback deploy worked.
func (ctx *Context) checkOrRollBack(svc *registry.Service, previous string, deployErr error, lock *boxLock) (rolledBackTo string, rolledBack bool, err error) {
	fmt.Fprintln(ctx.Err, ui.Info(fmt.Sprintf("checking %s health for up to %s", svc.Name, ctx.healthWithin())))
	herr := ctx.waitHealthy(svc)
	if herr == nil {
		fmt.Fprintln(ctx.Err, ui.OK(svc.Name+" is healthy"))
		return "", false, deployErr
	}
	failed := fmt.Errorf("health check failed after the deploy: %w", herr)
	if deployErr != nil {
		failed = fmt.Errorf("%v, and the health check failed after it: %w", deployErr, herr)
	}
	fmt.Fprintln(ctx.Err, ui.Warn(failed.Error()))
	if previous == "" {
		return "", false, fmt.Errorf("%w; nothing to roll back to", failed)
	}
	short := deploy.DescribePrevious(previous)
	if err := ctx.rollBack(svc, previous, lock.forRollback()); err != nil {
		return previous, false, fmt.Errorf("%w; rollback to %s failed: %v", failed, short, err)
	}
	if err := ctx.waitHealthy(svc); err != nil {
		return previous, true, fmt.Errorf("%w; rolled back to %s, which is unhealthy too: %v", failed, short, err)
	}
	fmt.Fprintln(ctx.Err, ui.OK(fmt.Sprintf("rolled back %s to %s; it is healthy", svc.Name, short)))
	return previous, true, fmt.Errorf("%w; rolled back to %s", failed, short)
}

// rollBack redeploys previous. lock, when set, guards it: the rollback runs
// only if the box marker still names the deploy being rolled back.
func (ctx *Context) rollBack(svc *registry.Service, previous string, lock *boxLock) error {
	plan, err := deploy.BuildRollback(svc, previous)
	if err != nil {
		return err
	}
	var stdin []byte
	if plan.HasStdin() {
		if a := plan.Archive; a != nil {
			if err := a.Fetch(runGit); err != nil {
				return err
			}
			if lock != nil && lock.keep != "" {
				lock.keep = a.Rev
			}
		}
		if stdin, err = plan.RenderStdin(ctx.Resolver, os.ReadFile); err != nil {
			return err
		}
	}
	return deployOne(ctx, svc, plan, stdin, lock)
}
