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
	Long: `Read the shared workplace-protocols.yaml — the tailnet-level facts describing where the
registry, poppy hub, and discovery host live — and show what it would configure.

By default it discovers the manifest: find the tailnet node carrying the distribution
tag and read workplace-protocols.yaml from it over SSH. Pass --file to read a local manifest
instead (useful before a tailnet exists). Pass --write to persist the registry
path and tailnet into ~/.houseparty/config.yaml.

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
		data, err := os.ReadFile(file)
		if err != nil {
			return nil, err
		}
		m, err := discovery.Parse(data)
		if err != nil {
			return nil, err
		}
		if err := m.Validate(); err != nil {
			return nil, err
		}
		return m, nil
	}
	if !tailnet.Available() {
		return nil, fmt.Errorf("tailscale CLI not installed; pass --file to read a local manifest")
	}
	st, err := tailnet.Fetch()
	if err != nil {
		return nil, err
	}
	return discovery.Resolve(st, "", discovery.SSHReader(""))
}

func printWorkplaceProtocols(ctx *Context, m *discovery.Manifest) {
	w := ctx.Out
	fmt.Fprintln(w, ui.Bold("workplace protocols")+ui.Dim(" — "+m.Tailnet))
	t := ui.NewTable("", "")
	t.Row("closet", m.Closet.Host+ui.Dim("  ("+m.ClosetTag()+")"))
	if m.Registry.Path != "" || m.Registry.Remote != "" {
		t.Row("registry", strings.TrimSpace(m.Registry.Path+"  "+ui.Dim(m.Registry.Remote)))
	}
	if m.Hub.Remote != "" {
		t.Row("hub", m.Hub.Remote)
	}
	if m.Mirror.Dir != "" {
		t.Row("mirror", m.Mirror.Host+":"+m.Mirror.Dir)
	}
	t.Render(w)
	for _, s := range m.Services {
		fmt.Fprintf(w, "%s %s %s\n", ui.Dim("service"), ui.Bold(s.Name), ui.Dim(s.Kind+" @ "+s.Host))
	}
}

// applyWorkplaceProtocols persists the registry path and tailnet suffix.
func applyWorkplaceProtocols(ctx *Context, m *discovery.Manifest) error {
	if m.Registry.Path == "" {
		return fmt.Errorf("manifest has no registry.path to configure; nothing written")
	}
	ctx.Cfg.RegistryPath = expandHome(m.Registry.Path)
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
