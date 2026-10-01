package cli

import (
	"bytes"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/madelinecameron/houseparty/internal/connect"
	"github.com/madelinecameron/houseparty/internal/deploy"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/ui"
)

var cmdDeploy = &Command{
	Name:  "deploy",
	Args:  "<project> <env> [service]",
	Short: "Deploy a service (or every deployable service in an env)",
	Long: `Run the deploy method declared on a service: docker compose (over ssh on the
target box), a Render deploy, or a custom script. With no service, deploy every
service in the env that declares a deploy config.

Always preview first:

  houseparty deploy acme prod --dry-run
  houseparty deploy acme prod web`,
	Run: runDeploy,
}

func runDeploy(ctx *Context, args []string) error {
	m, err := ctx.resolve(args, "optional")
	if err != nil {
		return err
	}
	var targets []*registry.Service
	if m.Service != nil {
		targets = []*registry.Service{m.Service}
	} else {
		for _, s := range m.Env.Services {
			if s.Deploy != nil {
				targets = append(targets, s)
			}
		}
		if len(targets) == 0 {
			return fmt.Errorf("%s has no services with a deploy config", m.Env.Key())
		}
	}

	// Every secret for every target resolves before any box is touched, so a
	// bad pointer cannot leave an env half deployed.
	plans := make([]*deploy.Plan, len(targets))
	appEnvs := make([][]byte, len(targets))
	for i, svc := range targets {
		plan, err := deploy.Build(svc)
		if err != nil {
			return fmt.Errorf("deploy %s: %w", svc.Name, err)
		}
		plans[i] = plan
		if len(plan.AppEnv) == 0 || ctx.DryRun {
			continue
		}
		if appEnvs[i], err = plan.RenderAppEnv(ctx.Resolver); err != nil {
			return fmt.Errorf("deploy %s: nothing was changed on %s: %w", svc.Name, svc.Host, err)
		}
	}

	for i, svc := range targets {
		if err := deployOne(ctx, svc, plans[i], appEnvs[i]); err != nil {
			return fmt.Errorf("deploy %s: %w", svc.Name, err)
		}
	}
	return nil
}

// deployOne runs a plan. appEnv, when the plan writes one, is the rendered
// app.env and reaches the box only as the remote command's stdin.
func deployOne(ctx *Context, svc *registry.Service, plan *deploy.Plan, appEnv []byte) error {
	// A compose deploy runs on the target box: wrap the command in ssh.
	var argv []string
	if plan.Remote != nil {
		cp, err := connect.Build(plan.Remote, connect.Options{
			DefaultUser: ctx.Cfg.DefaultSSHUser,
			Tailnet:     ctx.Cfg.Tailnet,
			Command:     remoteShell(plan),
		})
		if err != nil {
			return err
		}
		argv = cp.Argv
	} else {
		argv = plan.Argv
	}

	if ctx.DryRun {
		if plan.Dir != "" && plan.Remote == nil {
			fmt.Fprintf(ctx.Out, "%s cd %s\n", ui.Dim("#"), plan.Dir)
		}
		if len(plan.AppEnv) > 0 {
			fmt.Fprintf(ctx.Out, "%s writes %s (0600) via stdin: %s (values redacted)\n",
				ui.Dim("#"), plan.AppEnvPath(), strings.Join(plan.AppEnvKeys(), ", "))
		}
		fmt.Fprintln(ctx.Out, quoteArgv(argv))
		return nil
	}

	fmt.Fprintf(ctx.Err, "%s\n", ui.Info(plan.Note))
	if len(plan.AppEnv) > 0 {
		fmt.Fprintf(ctx.Err, "%s\n", ui.Info(fmt.Sprintf("writing %s: %s", plan.AppEnvPath(), strings.Join(plan.AppEnvKeys(), ", "))))
	}
	c := exec.Command(argv[0], argv[1:]...)
	if plan.Remote == nil {
		c.Dir = plan.Dir
	}
	c.Env = os.Environ()
	for k, v := range plan.Env {
		c.Env = append(c.Env, k+"="+v)
	}
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, ctx.Out, ctx.Err
	if appEnv != nil {
		c.Stdin = bytes.NewReader(appEnv)
	}
	if err := c.Run(); err != nil {
		return err
	}
	fmt.Fprintln(ctx.Err, ui.OK("deployed "+svc.Name))
	return nil
}

// remoteShell builds the command to run on the box for a compose deploy,
// including the cd into the app directory.
func remoteShell(plan *deploy.Plan) []string {
	// plan.Argv is ["sh","-c","docker compose ..."]; prepend the cd.
	inner := plan.Argv[len(plan.Argv)-1]
	if plan.Dir != "" {
		inner = fmt.Sprintf("cd %s && %s", plan.Dir, inner)
	}
	return []string{"sh", "-c", inner}
}

func quoteArgv(argv []string) string {
	out := ""
	for i, a := range argv {
		if i > 0 {
			out += " "
		}
		if containsSpace(a) {
			out += fmt.Sprintf("%q", a)
		} else {
			out += a
		}
	}
	return out
}

func containsSpace(s string) bool {
	for _, r := range s {
		if r == ' ' || r == '\t' {
			return true
		}
	}
	return false
}
