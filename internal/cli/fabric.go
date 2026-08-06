package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"example.invalid/legacy/fabric/discovery"
	"example.invalid/legacy/fabric/tailnet"

	"houseparty/internal/ui"
)

var cmdFabric = &Command{
	Name:  "fabric",
	Args:  "[--file PATH] [--write]",
	Short: "Discover the fabric manifest and self-configure from it",
	Long: `Read the shared fabric.yaml — the tailnet-level facts describing where the
registry, poppy hub, and discovery host live — and show what it would configure.

By default it discovers the manifest: find the tailnet node carrying the distribution
tag and read fabric.yaml from it over SSH. Pass --file to read a local manifest
instead (useful before a tailnet exists). Pass --write to persist the registry
path and tailnet into ~/.houseparty/config.yaml.

  houseparty fabric                       # discover and show
  houseparty fabric --file ./fabric.yaml  # read a local manifest
  houseparty fabric --write               # ...and self-configure
  houseparty fabric --json`,
	Run: runFabric,
}

func runFabric(ctx *Context, args []string) error {
	if popFlag(&args, "--json") {
		ctx.JSON = true
	}
	write := popFlag(&args, "--write")
	file := popStringFlag(&args, "--file")

	m, err := loadFabric(file)
	if err != nil {
		return err
	}

	if ctx.JSON {
		if err := ctx.writeJSON(m); err != nil {
			return err
		}
	} else {
		printFabric(ctx, m)
	}

	if write {
		return applyFabric(ctx, m)
	}
	if !ctx.JSON {
		fmt.Fprintln(ctx.Out, ui.Dim("run with --write to persist registry + tailnet into your config"))
	}
	return nil
}

// loadFabric reads the manifest from a local file, or discovers it over the
// tailnet when no file is given.
func loadFabric(file string) (*discovery.Manifest, error) {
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

func printFabric(ctx *Context, m *discovery.Manifest) {
	w := ctx.Out
	fmt.Fprintln(w, ui.Bold("fabric")+ui.Dim(" — "+m.Tailnet))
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

// applyFabric persists the registry path and tailnet suffix into the config.
func applyFabric(ctx *Context, m *discovery.Manifest) error {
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
