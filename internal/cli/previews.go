package cli

import (
	"fmt"
	"os"
	"os/exec"
	"time"

	"github.com/madelinecameron/houseparty/internal/preview"
	"github.com/madelinecameron/houseparty/internal/ui"
)

var cmdPreviews = &Command{
	Name:  "previews",
	Args:  "[--expired]",
	Short: "List preview expiry and automatic reaping policy",
	Long: `Report every environment with lifecycle.kind=preview. Expired previews remain
visible until their manifest is removed, including previews that require manual
cleanup.

  houseparty previews
  houseparty previews --expired
  houseparty previews --json`,
	Run: runPreviews,
}

var cmdReap = &Command{
	Name:  "reap",
	Args:  "<project> <env> [--execute] | --expired [--execute]",
	Short: "Plan or remove expired preview environments",
	Long: `Print exact reaping commands by default. --execute runs commands without a
shell and only after expiry. Bulk --expired selects previews that explicitly set
auto_reap: true; a named expired preview may be reaped manually.

  houseparty reap acme pr-123
  houseparty reap acme pr-123 --execute
  houseparty reap --expired
  houseparty reap --expired --execute`,
	Run: runReap,
}

func now(ctx *Context) time.Time {
	if ctx.Now != nil {
		return ctx.Now()
	}
	return time.Now()
}

func previewEntries(ctx *Context) ([]preview.Entry, error) {
	reg, err := ctx.Registry()
	if err != nil {
		return nil, err
	}
	return preview.List(reg, now(ctx))
}

func runPreviews(ctx *Context, args []string) error {
	expiredOnly := popFlag(&args, "--expired")
	if len(args) != 0 {
		return fmt.Errorf("usage: houseparty previews [--expired]")
	}
	entries, err := previewEntries(ctx)
	if err != nil {
		return err
	}
	if expiredOnly {
		entries = preview.Expired(entries, false)
	}
	if ctx.JSON {
		return ctx.writeJSON(entries)
	}
	if len(entries) == 0 {
		fmt.Fprintln(ctx.Out, ui.OK("no matching previews"))
		return nil
	}
	table := ui.NewTable("PREVIEW", "EXPIRES", "STATE", "REAP")
	for _, entry := range entries {
		reap := "manual"
		if entry.AutoReap {
			reap = "automatic"
		}
		table.Row(entry.Key(), entry.ExpiresAt.Format(time.RFC3339), string(entry.State), reap)
	}
	table.Render(ctx.Out)
	return nil
}

func runReap(ctx *Context, args []string) error {
	allExpired := popFlag(&args, "--expired")
	execute := popFlag(&args, "--execute")
	reg, err := ctx.actionRegistry()
	if err != nil {
		return err
	}
	entries, err := preview.List(reg, now(ctx))
	if err != nil {
		return err
	}

	var targets []preview.Entry
	if allExpired {
		if len(args) != 0 {
			return fmt.Errorf("--expired cannot be combined with a named preview")
		}
		targets = preview.Expired(entries, true)
	} else {
		if len(args) != 2 {
			return fmt.Errorf("usage: houseparty reap <project> <env> [--execute] | --expired [--execute]")
		}
		key := args[0] + "/" + args[1]
		for _, entry := range preview.Expired(entries, false) {
			if entry.Key() == key {
				targets = append(targets, entry)
			}
		}
		if len(targets) == 0 {
			return fmt.Errorf("%s is not an expired preview", key)
		}
	}

	if len(targets) == 0 {
		fmt.Fprintln(ctx.Out, ui.OK("no expired auto-reap previews"))
		return nil
	}
	for _, target := range targets {
		if len(target.Argv) == 0 {
			return fmt.Errorf("%s has no reap command", target.Key())
		}
		fmt.Fprintf(ctx.Out, "%s %s\n", target.Key(), quoteArgv(target.Argv))
		if !execute {
			fmt.Fprintf(ctx.Out, "%s remove manifest %s\n", target.Key(), target.Manifest)
			continue
		}
		command := exec.Command(target.Argv[0], target.Argv[1:]...)
		command.Dir = target.Dir
		command.Env = os.Environ()
		command.Stdin, command.Stdout, command.Stderr = os.Stdin, ctx.Out, ctx.Err
		if err := command.Run(); err != nil {
			return fmt.Errorf("reap %s: %w", target.Key(), err)
		}
		if err := os.Remove(target.Manifest); err != nil {
			return fmt.Errorf("reap %s succeeded but remove manifest: %w", target.Key(), err)
		}
		fmt.Fprintln(ctx.Err, ui.OK("reaped "+target.Key()+" and removed its manifest"))
	}
	return nil
}
