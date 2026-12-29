package cli

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/madelinecameron/houseparty/internal/connect"
	"github.com/madelinecameron/houseparty/internal/ui"
)

var cmdRun = &Command{
	Name:  "run",
	Args:  "<project> <env> <service> -- <command>...",
	Short: "Run a one-off command on a service (non-interactive)",
	Long: `Run a command on a service over its connect method without opening an
interactive shell. Everything after -- is the remote command.

  houseparty run acme prod web -- journalctl -u app --since -1h
  houseparty run acme prod web -- docker ps`,
	Run: runRun,
}

func runRun(ctx *Context, args []string) error {
	pos, cmd := splitDashDash(args)
	if len(cmd) == 0 || strings.TrimSpace(cmd[0]) == "" {
		return fmt.Errorf("no command given; usage: houseparty run <project> <env> <service> -- <command>")
	}
	if err := actionArgs(pos, "houseparty run <project> <env> <service> -- <command>", 3, 3); err != nil {
		return err
	}
	reg, err := ctx.actionRegistry()
	if err != nil {
		return err
	}
	m, err := reg.ActionTarget(pos[0], pos[1], pos[2])
	if err != nil {
		return err
	}
	svc := m.Service
	if !svc.Shellable() {
		return fmt.Errorf("service %q (connect=%s) does not support running commands", svc.Name, svc.Connect)
	}
	plan, err := connect.Build(svc, connect.Options{
		DefaultUser: ctx.Cfg.DefaultSSHUser,
		Tailnet:     ctx.Cfg.Tailnet,
		Command:     cmd,
	})
	if err != nil {
		return err
	}
	if ctx.DryRun {
		fmt.Fprintln(ctx.Out, plan.String())
		return nil
	}
	fmt.Fprintf(ctx.Err, "%s\n", ui.Dim("→ "+plan.Note))
	c := exec.Command(plan.Argv[0], plan.Argv[1:]...)
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, ctx.Out, ctx.Err
	return c.Run()
}

// splitDashDash splits args at the first "--".
func splitDashDash(args []string) (before, after []string) {
	for i, a := range args {
		if a == "--" {
			return args[:i], args[i+1:]
		}
	}
	return args, nil
}
