package cli

import (
	"fmt"
	"os"
	"os/exec"
	"syscall"

	"github.com/madelinecameron/houseparty/internal/connect"
	"github.com/madelinecameron/houseparty/internal/ui"
)

var cmdJoin = &Command{
	Name:  "join",
	Args:  "<project> <env> [service]",
	Short: "Connect to a service: SSH into a box, or open a DB/cache client",
	Long: `Resolve a service and hand your terminal to the right connection:

  * app / proxy boxes      -> tailscale ssh (or ssh)
  * render services        -> render ssh
  * managed postgres/redis -> psql / redis-cli via a resolved connection secret

Use exact project, environment, and service names. Omit the service to use
the primary service when it is unambiguous. Use --dry-run to print the exact
command with secrets redacted.

  houseparty join acme prod
  houseparty join acme prod db
  houseparty join acme prod --dry-run`,
	Run: runJoin,
}

func runJoin(ctx *Context, args []string) error {
	if err := actionArgs(args, "houseparty join <project> <env> [service]", 2, 3); err != nil {
		return err
	}
	reg, err := ctx.actionRegistry()
	if err != nil {
		return err
	}
	var service *string
	if len(args) == 3 {
		service = &args[2]
	}
	m, err := reg.JoinTarget(args[0], args[1], service)
	if err != nil {
		return err
	}
	svc := m.Service
	if service == nil {
		fmt.Fprintf(ctx.Err, "%s\n", ui.Dim("→ primary service: "+svc.Name))
	}

	opt := connect.Options{
		DefaultUser: ctx.Cfg.DefaultSSHUser,
		Tailnet:     ctx.Cfg.Tailnet,
	}

	plan, err := connect.Build(svc, opt)
	if err != nil {
		return err
	}

	// Resolve a required connection secret (only now, only if actually joining).
	if plan.NeedsSecret != "" {
		if ctx.DryRun {
			fmt.Fprintf(ctx.Err, "%s\n", ui.Dim("would resolve secret: "+plan.NeedsSecret))
		} else {
			val, err := ctx.Resolver.Resolve(plan.NeedsSecret)
			if err != nil {
				return fmt.Errorf("resolve connection secret: %w", err)
			}
			connect.BindSecret(plan, val)
		}
	}

	if ctx.DryRun {
		fmt.Fprintln(ctx.Out, plan.String())
		return nil
	}

	bin, err := exec.LookPath(plan.Argv[0])
	if err != nil {
		return fmt.Errorf("%q not found in PATH (needed to %s)", plan.Argv[0], plan.Note)
	}
	fmt.Fprintf(ctx.Err, "%s\n", ui.Dim("→ "+plan.Note))

	// Replace this process with the connection so the user gets a native,
	// fully-interactive session (correct TTY, signals, exit code).
	env := os.Environ()
	if err := syscall.Exec(bin, plan.Argv, env); err != nil {
		return fmt.Errorf("exec %s: %w", plan.Argv[0], err)
	}
	return nil // unreachable on success
}
