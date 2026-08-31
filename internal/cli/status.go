package cli

import (
	"fmt"

	"github.com/madelinecameron/houseparty/internal/providers"
	"github.com/madelinecameron/houseparty/internal/reconcile"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/ui"
	"github.com/madelinecameron/workplace-protocols/tailnet"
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
  houseparty status --json

Scoping narrows which services are reconciled, not what counts as known: the
live sweep is global either way, and hosts or resources belonging to another
project are that project's, not untracked.`,
	Run: runStatus,
}

func runStatus(ctx *Context, args []string) error {
	reg, err := ctx.Registry()
	if err != nil {
		return err
	}

	envs, only, err := selectEnvs(reg, args)
	if err != nil {
		return err
	}
	if only != "" {
		return errWholeEnv("status")
	}

	in := gatherLive(ctx)
	// Ownership comes from the whole registry, never from envs: the live sweep
	// is global, so scoping it would report every other project as drift.
	rep := reconcile.Run(envs, registry.Own(reg.Envs), in)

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
		res, gathered, errs := providers.Gather(active)
		in.Resources = res
		// Only providers that answered count as checked. One that errored has an
		// unknown inventory, not an empty one.
		in.ProvidersChecked = gathered
		for _, e := range errs {
			fmt.Fprintln(ctx.Err, ui.Warn(e.Error()))
		}

		// Identity is a second, deeper read: the inventory above describes the
		// boxes, this asks the machines inside them who they think they are.
		// Only a hypervisor we own can answer, so on a fleet of rented boxes
		// this gathers nothing and the checks that need it stay silent.
		readings, errs := providers.GatherGuests(active)
		in.Guests = guestsFrom(readings)
		for _, e := range errs {
			fmt.Fprintln(ctx.Err, ui.Warn(e.Error()))
		}
	}
	return in
}

func guestsFrom(readings []providers.GuestReading) []reconcile.Guest {
	out := make([]reconcile.Guest, 0, len(readings))
	for _, r := range readings {
		out = append(out, reconcile.Guest{
			Provider:    r.Provider,
			ID:          r.ID,
			Name:        r.Name,
			Hostname:    r.Hostname,
			TailnetAddr: r.TailnetAddr,
		})
	}
	return out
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
