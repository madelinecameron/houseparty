package cli

import (
	"context"
	"fmt"

	"github.com/madelinecameron/houseparty/internal/livestatus"
	"github.com/madelinecameron/houseparty/internal/metrics"
	"github.com/madelinecameron/houseparty/internal/reconcile"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/ui"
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

The report also lists an observation for each machine, service and scheduled
job (explicit jobs and role: cron services): the registry's lifecycle and
expected availability next to what was seen, where, when and how fresh, and the
check gaps for whatever could not be read. A source that was not read leaves a
state unknown, never missing. Scheduled jobs are read from fleet telemetry in
the metrics store, found the way deploy pushes find it (HOUSEPARTY_METRICS_URL,
else the registry's metrics service). A job's target is the unit its installed
timer starts, and it counts only when it is a service's registered log unit on
that machine. Execution never claims success: failed, in_progress or
not_observed.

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

	base, _ := metrics.URL(ctx.serviceURL("metrics"))
	in := livestatus.Gather(context.Background(), base, func(msg string) { fmt.Fprintln(ctx.Err, ui.Warn(msg)) })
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

func printReport(ctx *Context, rep *reconcile.Report) {
	w := ctx.Out
	if len(rep.SourcesRun) > 0 {
		fmt.Fprintln(w, ui.Dim("checked against: "+join(rep.SourcesRun, ", ")))
	}
	for _, u := range rep.Unchecked {
		fmt.Fprintln(w, ui.Dim("skipped: "+u))
	}
	if len(rep.Findings) == 0 {
		printObservations(ctx, rep)
		if n := attention(rep); n > 0 {
			fmt.Fprintln(w, ui.Warn(fmt.Sprintf("no drift findings, but %d observation(s) differ from the registry or could not be read", n)))
		} else {
			fmt.Fprintln(w, ui.OK("no drift — registry matches reality (for what could be checked)"))
		}
		return
	}
	fmt.Fprintln(w)
	printObservations(ctx, rep)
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

// printObservations lists intent next to what was observed, then what could
// not be checked.
func printObservations(ctx *Context, rep *reconcile.Report) {
	w := ctx.Out
	if len(rep.Observations) > 0 {
		fmt.Fprintln(w)
		fmt.Fprintln(w, ui.Bold("live infrastructure"))
	}
	for _, o := range rep.Observations {
		line := fmt.Sprintf("%s %s  lifecycle=%s expected=%s state=%s availability=%s source=%s freshness=%s",
			o.Kind, o.Ref, o.Lifecycle, o.Expected, o.State, o.Availability, o.Source, o.Freshness)
		if o.ObservedAt != "" {
			line += " at=" + o.ObservedAt
		}
		if o.RegisteredUnit != "" {
			line += " registered_unit=" + o.RegisteredUnit
		}
		if o.LastTrigger != "" {
			line += " last_trigger=" + o.LastTrigger
		}
		if o.Target != "" {
			line += " target=" + o.Target
		}
		if o.Execution != "" {
			line += " execution=" + o.Execution
		}
		if o.Detail != "" {
			line += " (" + o.Detail + ")"
		}
		fmt.Fprintln(w, line)
	}
	for _, g := range rep.CheckGaps {
		fmt.Fprintln(w, ui.Dim(fmt.Sprintf("check gap: %s via %s: %s", g.Ref, g.Source, g.Reason)))
	}
}

// attention counts observations that differ from the registry's intent or
// could not be read.
func attention(rep *reconcile.Report) int {
	n := 0
	for _, o := range rep.Observations {
		if o.Attention() {
			n++
		}
	}
	return n
}
