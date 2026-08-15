package cli

import (
	"fmt"
	"time"

	"example.invalid/legacy/fabric/tailnet"
	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/fabric"
	"github.com/madelinecameron/houseparty/internal/fleet"
	"github.com/madelinecameron/houseparty/internal/poppybridge"
	"github.com/madelinecameron/houseparty/internal/ui"
)

var cmdFleet = &Command{
	Name:  "fleet",
	Args:  "",
	Short: "Reconcile the fabric toolchain contract against what machines report installed",
	Long: `Diff intent (fabric.yaml's toolchain block — which tools, at which
versions, every machine should carry) against reality (the daemons each machine
publishes via poppy). Reports machines that are behind, missing a tool, or
running something the contract doesn't mention. Read-only.

Where the prod-facing 'status' reconciles services, 'fleet' reconciles the
machines' own toolchain — the guarantee that poppy/houseparty/operations are
actually present and current everywhere, not deployed piecemeal.

  houseparty fleet          # the whole fleet
  houseparty fleet --json

Requires a fabric.yaml (see HOUSEPARTY_FABRIC) and, for the installed side,
poppy on PATH. Tool scoping by Tailscale tag ('where:') uses live tailnet tags
when available.`,
	Run: runFleet,
}

func runFleet(ctx *Context, args []string) error {
	if len(args) > 0 {
		return fmt.Errorf("fleet takes no arguments")
	}

	fab, err := loadFabric(ctx.Cfg)
	if err != nil {
		if fabric.IsNotFound(err) {
			return fmt.Errorf("%w\n  create a fleet manifest and point HOUSEPARTY_FABRIC at it", err)
		}
		return err
	}
	if len(fab.Toolchain.Tools) == 0 {
		return fmt.Errorf("%s has no toolchain.tools — nothing to reconcile", fab.SourcePath())
	}

	machines, poppyNote := gatherInstalled(ctx)
	tagsOf := tagLookup(ctx)

	rep := fleet.Reconcile(fab.Toolchain, machines, tagsOf)

	if ctx.JSON {
		return ctx.writeJSON(rep)
	}
	printFleet(ctx, rep, fab, poppyNote)
	if !rep.Converged() {
		return fmt.Errorf("fleet not converged")
	}
	return nil
}

// loadFabric resolves the effective fabric.yaml path and loads it.
func loadFabric(cfg *config.Config) (*fabric.Fabric, error) {
	path := cfg.FabricPath
	if path == "" {
		path = fabric.DefaultPath(cfg.RegistryPath, config.ConfigDir())
	}
	return fabric.Load(path)
}

// gatherInstalled asks poppy for each machine's reported toolchain, degrading
// to an empty fleet (with an explanatory note) when poppy is unavailable.
func gatherInstalled(ctx *Context) ([]poppybridge.MachineTools, string) {
	if !poppybridge.Available() {
		return nil, "poppy not on PATH — installed versions unknown; showing contract only"
	}
	f, err := poppybridge.Load(5 * time.Second)
	if err != nil {
		return nil, "poppy status --json failed: " + err.Error()
	}
	return f.Installed(), ""
}

// tagLookup returns a machine→tags function backed by live Tailscale, or nil
// when Tailscale can't be reached (fleet then skips 'where' scoping).
func tagLookup(ctx *Context) func(string) []string {
	if !tailnet.Available() {
		return nil
	}
	st, err := tailnet.Fetch()
	if err != nil {
		fmt.Fprintln(ctx.Err, ui.Dim("skipped tailscale tag scoping: "+err.Error()))
		return nil
	}
	return func(machine string) []string {
		if n := st.Lookup(machine); n != nil {
			return n.Tags
		}
		return nil
	}
}

func printFleet(ctx *Context, rep *fleet.Report, fab *fabric.Fabric, note string) {
	w := ctx.Out
	fmt.Fprintln(w, ui.Dim(fmt.Sprintf("contract: %s · channel %s · %d tools",
		fab.SourcePath(), fab.Toolchain.Channel, len(fab.Toolchain.Tools))))
	if note != "" {
		fmt.Fprintln(w, ui.Warn(note))
	}
	if len(rep.Rows) == 0 {
		fmt.Fprintln(w, ui.Info("no machines reported by poppy"))
		return
	}
	fmt.Fprintln(w)

	tbl := ui.NewTable("MACHINE", "TOOL", "WANT", "HAVE", "STATE")
	for _, row := range rep.Rows {
		for i, c := range row.Cells {
			m := ""
			if i == 0 {
				m = row.Machine
			}
			tbl.Row(m, c.Tool, c.Want, dash(c.Have), stateLabel(c.State))
		}
		for _, e := range row.Extras {
			tbl.Row("", ui.Dim(e.Name), "—", e.Version, ui.Dim("unmanaged"))
		}
	}
	tbl.Render(w)

	fmt.Fprintln(w)
	if rep.Converged() {
		fmt.Fprintln(w, ui.OK("fleet converged — every machine on the contract"))
	} else {
		fmt.Fprintln(w, ui.Warn("fleet has drift — machines behind or missing tools above"))
	}
}

func stateLabel(s fleet.State) string {
	switch s {
	case fleet.OK:
		return ui.Green("ok")
	case fleet.Behind:
		return ui.Red("behind")
	case fleet.Missing:
		return ui.Red("missing")
	case fleet.Differs:
		return ui.Yellow("differs")
	case fleet.Ahead:
		return ui.Yellow("ahead")
	default:
		return ui.Dim("unknown")
	}
}

func dash(s string) string {
	if s == "" {
		return "—"
	}
	return s
}
