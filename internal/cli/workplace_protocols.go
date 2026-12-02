package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/madelinecameron/workplace-protocols/discovery"
	"github.com/madelinecameron/workplace-protocols/tailnet"

	"github.com/madelinecameron/houseparty/internal/ui"
)

var cmdWorkplaceProtocols = &Command{
	Name:  "workplace-protocols",
	Args:  "[--file PATH] [--write]",
	Short: "Discover the workplace protocols and self-configure",
	Long: `Read the shared workplace-protocols.yaml — the tailnet and the services the fleet
shares, such as the registry and poppy hub — and show what it would configure.

By default it discovers the manifest: find the tailnet node tagged tag:workplace
and read workplace-protocols.yaml from it over SSH. Pass --file to read a local
manifest instead (useful before a tailnet exists). Pass --write to persist the
registry checkout path and tailnet into ~/.houseparty/config.yaml. The checkout
path is the "checkout" parameter of the "registry" service.

  houseparty workplace-protocols
  houseparty workplace-protocols --file ./workplace-protocols.yaml
  houseparty workplace-protocols --write
  houseparty workplace-protocols --json`,
	Run: runWorkplaceProtocols,
}

func runWorkplaceProtocols(ctx *Context, args []string) error {
	if popFlag(&args, "--json") {
		ctx.JSON = true
	}
	write := popFlag(&args, "--write")
	file := popStringFlag(&args, "--file")

	if file == "" && !tailnet.Available() {
		fmt.Fprintln(ctx.Out, ui.Dim("tailscale CLI not installed, so there is no workplace-protocols.yaml to discover; pass --file to read a local one"))
		return nil
	}
	m, err := discoverWorkplaceProtocols(file)
	if err != nil {
		return err
	}

	if ctx.JSON {
		if err := ctx.writeJSON(m); err != nil {
			return err
		}
	} else {
		printWorkplaceProtocols(ctx, m)
	}

	if write {
		return applyWorkplaceProtocols(ctx, m)
	}
	if !ctx.JSON {
		fmt.Fprintln(ctx.Out, ui.Dim("run with --write to persist registry + tailnet into your config"))
	}
	return nil
}

// discoverWorkplaceProtocols reads a local manifest or discovers one over the
// tailnet when no file is given.
func discoverWorkplaceProtocols(file string) (*discovery.Manifest, error) {
	if file != "" {
		return discovery.Load(file)
	}
	st, err := tailnet.Fetch()
	if err != nil {
		return nil, err
	}
	return discovery.Resolve(st, "", discovery.SSHReader(""))
}

func printWorkplaceProtocols(ctx *Context, m *discovery.Manifest) {
	w := ctx.Out
	fmt.Fprintln(w, ui.Bold("workplace protocols")+ui.Dim(" — "+m.Tailnet+" from "+m.Source))
	t := ui.NewTable("", "")
	for _, s := range m.Services {
		t.Row(s.Name, s.URL)
	}
	t.Render(w)
}

// applyWorkplaceProtocols persists the registry checkout path and tailnet suffix.
func applyWorkplaceProtocols(ctx *Context, m *discovery.Manifest) error {
	registry, _ := m.Service("registry")
	checkout := registry.Parameters["checkout"]
	if checkout == "" {
		return fmt.Errorf("manifest has no registry service with a checkout parameter; nothing written")
	}
	ctx.Cfg.RegistryPath = expandHome(checkout)
	if m.Tailnet != "" {
		ctx.Cfg.Tailnet = m.Tailnet
	}
	if err := ctx.Cfg.Save(); err != nil {
		return err
	}
	fmt.Fprintln(ctx.Out, ui.OK("wrote registry="+ctx.Cfg.RegistryPath+" tailnet="+m.Tailnet+" to config"))
	return nil
}

// popFlag lives in cost.go — this file had grown its own identical copy while
// the two branches were apart.

// popStringFlag removes "--name value" from args, returning the value ("" if
// absent). Mirrors popFlag for a flag that takes a value.
func popStringFlag(args *[]string, name string) string {
	out := (*args)[:0]
	val := ""
	for i := 0; i < len(*args); i++ {
		a := (*args)[i]
		if a == name && i+1 < len(*args) {
			val = (*args)[i+1]
			i++
			continue
		}
		if strings.HasPrefix(a, name+"=") {
			val = strings.TrimPrefix(a, name+"=")
			continue
		}
		out = append(out, a)
	}
	*args = out
	return val
}

func expandHome(p string) string {
	if p == "~" || strings.HasPrefix(p, "~/") {
		if home, err := os.UserHomeDir(); err == nil {
			return filepath.Join(home, strings.TrimPrefix(p, "~"))
		}
	}
	return p
}
