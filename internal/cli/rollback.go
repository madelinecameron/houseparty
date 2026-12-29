package cli

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/connect"
	"github.com/madelinecameron/houseparty/internal/deploy"
	"github.com/madelinecameron/houseparty/internal/health"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/shellquote"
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

// readPrevious reads the installed rollback target for a diagnostic.
func (ctx *Context) readPrevious(svc *registry.Service) string {
	cmd, err := deploy.PreviousCommand(svc)
	if err == nil {
		if out, err := ctx.onBox(svc, cmd); err == nil {
			prev, _ := deploy.ParsePrevious(svc, out)
			return prev
		}
	}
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

// rollbackBaseline reads the predecessor and any dependency images in one
// observation. The deploy checks the same observation again under its lock
// before it changes the service.
func (ctx *Context) rollbackBaseline(svc *registry.Service, plan *deploy.Plan, lock *boxLock) (string, map[string]string, error) {
	cmd, err := deploy.PreviousCommand(svc)
	if err != nil {
		return "", nil, err
	}
	if replacesDependencies(svc) {
		cmd = deploy.ImagesCommand(svc)
	}
	if svc.Deploy.Method == "compose" {
		cmd = composeBaselineCommand(cmd, plan, lock.markerPath())
	}
	raw, err := ctx.onBox(svc, cmd)
	if err != nil {
		return "", nil, err
	}
	var previous string
	var images map[string]string
	bootstrapping := strings.HasPrefix(raw, missingManagedBaseline+"\n")
	switch {
	case bootstrapping:
		fmt.Fprintln(ctx.Err, ui.Warn(svc.Name+" cannot read the Compose baseline while managed deploy files are missing; this attempt has no rollback target"))
	case replacesDependencies(svc):
		images, err = deploy.ParseImages(svc, raw)
		previous = images[svc.Deploy.Service]
	default:
		previous, err = deploy.ParsePrevious(svc, raw)
	}
	if err != nil {
		return "", nil, err
	}
	if previous == "" && !bootstrapping {
		fmt.Fprintln(ctx.Err, ui.Warn(svc.Name+" has no previous revision on the box; a failed health check cannot roll back"))
	}
	lock.before = &boxRead{command: cmd, value: strings.TrimRight(raw, "\n")}
	return previous, images, nil
}

const missingManagedBaseline = "houseparty: missing managed deploy files"

// A Compose project can be unreadable until the deploy supplies its files.
// In that case compare the missing files and existing marker under the lock
// and proceed with no rollback target.
func composeBaselineCommand(cmd []string, plan *deploy.Plan, marker string) []string {
	var files []string
	if plan.HasAppEnv() {
		files = append(files, plan.AppEnvPath())
	}
	for _, name := range plan.EnvFileNames() {
		files = append(files, plan.EnvFilePath(name))
	}
	for _, f := range plan.Files {
		files = append(files, plan.DestPath(f))
	}
	if len(files) == 0 {
		return cmd
	}
	return []string{"sh", "-c", fmt.Sprintf(`if baseline=$(%s); then printf '%%s' "$baseline"; exit 0; fi
		cd %s || exit 1
		missing=$(for path in %s; do
			if [ ! -e "$path" ] && [ ! -L "$path" ]; then printf '%%s\n' "$path"; fi
		done)
		[ -n "$missing" ] || exit 1
		printf '%%s\n%%s\n' %s "$missing"
		if [ -e "%s" ] || [ -L "%s" ]; then cat "%s"; fi`,
		shellquote.Join(cmd), shellquote.Quote(plan.Dir), shellquote.Join(files),
		shellquote.Quote(missingManagedBaseline), marker, marker, marker)}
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
func (ctx *Context) checkOrRollBack(svc *registry.Service, previous, rollbackBlock string, deployErr error, lock *boxLock) (rolledBackTo string, rolledBack bool, err error) {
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
	if rollbackBlock != "" {
		return "", false, fmt.Errorf("%w; no revert: %s", failed, rollbackBlock)
	}
	short := deploy.DescribePrevious(previous)
	if err := ctx.rollBack(svc, previous, lock); err != nil {
		return previous, false, fmt.Errorf("%w; rollback to %s failed: %v", failed, short, err)
	}
	if err := ctx.waitHealthy(svc); err != nil {
		return previous, true, fmt.Errorf("%w; rolled back to %s, which is unhealthy too: %v", failed, short, err)
	}
	fmt.Fprintln(ctx.Err, ui.OK(fmt.Sprintf("rolled back %s to %s; it is healthy", svc.Name, short)))
	return previous, true, fmt.Errorf("%w; rolled back to %s", failed, short)
}

// rollBack redeploys previous only if the box marker still names the deploy
// being rolled back.
func (ctx *Context) rollBack(svc *registry.Service, previous string, lock *boxLock) error {
	if lock == nil {
		return fmt.Errorf("rollback requires the deploy's lock and ID")
	}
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
		}
		if stdin, err = plan.RenderStdin(ctx.Resolver, os.ReadFile); err != nil {
			return err
		}
	}
	return deployOne(ctx, svc, plan, stdin, lock.forAttempt())
}

// migrationRollbackBlock gives the reason to leave a release in place when
// declared migrations changed or their safety cannot be checked.
func migrationRollbackBlock(d *registry.Deploy, a *deploy.Archive, previous string, git deploy.Git) string {
	m := d.Migrations
	if m == nil {
		if d.Migrate != "" {
			return "deploy.migrate is configured and migration compatibility is unknown"
		}
		return ""
	}
	if m.None {
		return ""
	}
	const unknown = "could not verify that deploy.migrations stayed unchanged"
	if a == nil || a.Rev == "" || previous == "" {
		return unknown
	}
	if previous == a.Rev {
		return ""
	}
	out, err := git(a.Checkout, "diff", "--no-renames", "--name-only", "-z", previous, a.Rev, "--")
	if err != nil {
		return unknown
	}
	for _, file := range strings.Split(string(out), "\x00") {
		if m.Matches(file) {
			return "files declared in deploy.migrations changed"
		}
	}
	return ""
}

func rollbackPlan(d *registry.Deploy) (string, string) {
	if d.Method == "compose" {
		if why := migrationRollbackBlock(d, nil, "", nil); why != "" {
			return "", why
		}
	}
	target := "to what runs now"
	if d.Migrations != nil && !d.Migrations.None {
		target += " when the declared migrations can be verified unchanged"
	}
	return target, ""
}
