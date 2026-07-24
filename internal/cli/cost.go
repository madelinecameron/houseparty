package cli

import (
	"fmt"
	"sort"

	"houseparty/internal/cost"
	"houseparty/internal/providers"
	"houseparty/internal/registry"
	"houseparty/internal/ui"
)

var cmdCost = &Command{
	Name:  "cost",
	Args:  "[project] [env]",
	Short: "Estimate monthly spend by project and flag untracked (orphan) resources",
	Long: `Correlate the registry against live provider inventory and estimate monthly
spend, attributed by provider_id to project/env/service. Resources that exist
at a provider but are referenced by no manifest are flagged as orphans — the
money-losing case. Estimates use the price a provider states inline (Hetzner)
or an embedded price book (Vultr, Render); anything unpriced is listed, never
counted as zero.

  houseparty cost                 # spend by project, then orphans
  houseparty cost --orphans       # only untracked billable resources
  houseparty cost acme         # scope to a project
  houseparty cost acme prod    # scope to an env
  houseparty cost --json

Amounts mix provider billing currencies (Hetzner is EUR) and are a ballpark,
not an invoice.`,
	Run: runCost,
}

func runCost(ctx *Context, args []string) error {
	orphansOnly := popFlag(&args, "--orphans")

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

	book, err := cost.DefaultBook()
	if err != nil {
		return err
	}

	active, skipped := providers.Detected()
	var res []providers.Resource
	if len(active) > 0 {
		r, errs := providers.GatherAll(active)
		res = r
		for _, e := range errs {
			fmt.Fprintln(ctx.Err, ui.Warn(e.Error()))
		}
	}

	rep := cost.Estimate(envs, res, book)
	rep.Unchecked = skipped

	if ctx.JSON {
		return ctx.writeJSON(rep)
	}
	printCost(ctx, rep, orphansOnly)
	return nil
}

func printCost(ctx *Context, rep *cost.Report, orphansOnly bool) {
	w := ctx.Out
	for _, u := range rep.Unchecked {
		fmt.Fprintln(w, ui.Dim("skipped: "+u))
	}

	if !orphansOnly {
		if len(rep.ByProject) == 0 {
			fmt.Fprintln(w, ui.Dim("no priced resources matched any manifest"))
		} else {
			t := ui.NewTable("PROJECT", "MONTHLY")
			for _, p := range projectsByCost(rep.ByProject) {
				t.Row(p, money(rep.ByProject[p]))
			}
			t.Render(w)
			fmt.Fprintln(w)
		}
	}

	if len(rep.Orphans) > 0 {
		fmt.Fprintln(w, ui.Bold("Orphans")+ui.Dim(" — billable, in no manifest:"))
		t := ui.NewTable("PROVIDER", "NAME", "KIND", "SIZE", "MONTHLY")
		for _, o := range rep.Orphans {
			t.Row(o.Provider, o.Name, o.Kind, o.Size, priceCell(o))
		}
		t.Render(w)
		fmt.Fprintln(w)
	} else if orphansOnly {
		fmt.Fprintln(w, ui.OK("no orphans — every billable resource is in a manifest"))
	}

	if len(rep.Unpriced) > 0 && !orphansOnly {
		fmt.Fprintf(w, ui.Dim("%d resource(s) unpriced (no inline price, size not in book): %s\n"),
			len(rep.Unpriced), unpricedNames(rep.Unpriced))
	}

	fmt.Fprintf(w, ui.Bold("total ~%s/mo")+ui.Dim("  (orphans ~%s/mo)\n"),
		money(rep.TotalUSD), money(rep.OrphanUSD))
}

// popFlag removes a boolean flag from args if present, returning whether it was.
func popFlag(args *[]string, name string) bool {
	out := (*args)[:0]
	found := false
	for _, a := range *args {
		if a == name {
			found = true
			continue
		}
		out = append(out, a)
	}
	*args = out
	return found
}

// projectsByCost orders project names by monthly spend descending, ties broken
// by name, so the biggest line is always on top.
func projectsByCost(m map[string]float64) []string {
	ks := make([]string, 0, len(m))
	for k := range m {
		ks = append(ks, k)
	}
	sort.Slice(ks, func(i, j int) bool {
		if m[ks[i]] != m[ks[j]] {
			return m[ks[i]] > m[ks[j]]
		}
		return ks[i] < ks[j]
	})
	return ks
}

func money(v float64) string { return fmt.Sprintf("$%.2f", v) }

func priceCell(l cost.Line) string {
	if !l.Priced {
		return ui.Dim("?")
	}
	return money(l.MonthlyUSD)
}

func unpricedNames(ls []cost.Line) string {
	names := make([]string, 0, len(ls))
	for _, l := range ls {
		names = append(names, l.Name)
	}
	return join(names, ", ")
}
