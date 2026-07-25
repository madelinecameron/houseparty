package cli

import (
	"fmt"

	"example.invalid/legacy/fabric/tailnet"
	"houseparty/internal/providers"
	"houseparty/internal/reconcile"
	"houseparty/internal/registry"
	"houseparty/internal/ui"
)

var cmdStatus = &Command{
	Name:  "status",
	Args:  "[project] [env]",
	Short: "Reconcile the registry against live Tailscale + provider inventory",
	Long: `Diff intent (the registry) against reality (tailnet nodes + provider
resources) and report drift: hosts that vanished, nodes not in any manifest,
suspended services, missing Tailscale tags. Read-only — it never changes
anything. Providers with no credentials in the environment are skipped and
noted.

  houseparty status                 # sweep everything
  houseparty status acme prod    # one environment
  houseparty status --json`,
	Run: runStatus,
}

func runStatus(ctx *Context, args []string) error {
	reg, err := ctx.Registry()
	if err != nil {
		return err
	}

	var envs []*registry.Env
	switch {
	case len(args) >= 2:
		m, err := reg.Resolve(args[0], args[1], "")
		if err != nil {
			return err
		}
		envs = []*registry.Env{m.Env}
	case len(args) == 1:
		proj, err := pickProject(reg, args[0])
		if err != nil {
			return err
		}
		envs = reg.EnvsOf(proj)
	default:
		envs = reg.Envs
	}

	in := gatherLive(ctx)
	rep := reconcile.Run(envs, in)

	if ctx.JSON {
		return ctx.writeJSON(rep)
	}
	printReport(ctx, rep)
	if rep.Max() >= reconcile.SevError {
		return fmt.Errorf("reconcile found errors")
	}
	return nil
}

// gatherLive collects tailnet + provider state, degrading gracefully when a
// source is unavailable.
func gatherLive(ctx *Context) reconcile.Inputs {
	in := reconcile.Inputs{}

	if tailnet.Available() {
		if st, err := tailnet.Fetch(); err != nil {
			in.TailscaleSkipped = err.Error()
		} else {
			in.Status = st
		}
	} else {
		in.TailscaleSkipped = "tailscale CLI not installed"
	}

	active, skipped := providers.Detected()
	in.ProvidersSkipped = skipped
	if len(active) > 0 {
		res, errs := providers.GatherAll(active)
		in.Resources = res
		for _, e := range errs {
			fmt.Fprintln(ctx.Err, ui.Warn(e.Error()))
		}
	}
	return in
}

func printReport(ctx *Context, rep *reconcile.Report) {
	w := ctx.Out
	if len(rep.SourcesRun) > 0 {
		fmt.Fprintln(w, ui.Dim("checked against: "+join(rep.SourcesRun, ", ")))
	}
	for _, u := range rep.Unchecked {
		fmt.Fprintln(w, ui.Dim("skipped: "+u))
	}
	if len(rep.Findings) == 0 {
		fmt.Fprintln(w, ui.OK("no drift — registry matches reality (for what could be checked)"))
		return
	}
	fmt.Fprintln(w)
	for _, f := range rep.Findings {
		line := fmt.Sprintf("%s  %s", ui.Bold(f.Ref), f.Message)
		switch f.Severity {
		case reconcile.SevError:
			fmt.Fprintln(w, ui.Bad(line))
		case reconcile.SevWarn:
			fmt.Fprintln(w, ui.Warn(line))
		case reconcile.SevInfo:
			fmt.Fprintln(w, ui.Info(line))
		default:
			fmt.Fprintln(w, ui.OK(line))
		}
	}
	fmt.Fprintln(w)
	e, wn, i := count(rep)
	fmt.Fprintf(w, ui.Dim("%d error · %d warn · %d info\n"), e, wn, i)
}

func count(rep *reconcile.Report) (errs, warns, infos int) {
	for _, f := range rep.Findings {
		switch f.Severity {
		case reconcile.SevError:
			errs++
		case reconcile.SevWarn:
			warns++
		case reconcile.SevInfo:
			infos++
		}
	}
	return
}
