package cli

import (
	"fmt"

	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/ui"
)

var cmdLs = &Command{
	Name:  "ls",
	Args:  "[project]",
	Short: "List all projects, environments, and services at a glance",
	Long: `List everything in the registry. With a project name, list just its
environments and services.

  houseparty ls
  houseparty ls acme
  houseparty ls --json`,
	Run: runLs,
}

func runLs(ctx *Context, args []string) error {
	reg, err := ctx.Registry()
	if err != nil {
		return err
	}
	envs := reg.Envs
	if len(args) >= 1 {
		proj, perr := pickProject(reg, args[0])
		if perr != nil {
			return perr
		}
		envs = reg.EnvsOf(proj)
	}

	if ctx.JSON {
		return ctx.writeJSON(envs)
	}
	if len(envs) == 0 {
		fmt.Fprintln(ctx.Out, ui.Dim("registry is empty ("+ctx.Cfg.RegistryPath+")"))
		return nil
	}

	t := ui.NewTable("PROJECT", "ENV", "MACHINES", "SERVICES", "PROVIDERS")
	for _, e := range envs {
		t.Row(e.Project, e.Env, machinesSummary(e), servicesSummary(e), providersSummary(e))
	}
	t.Render(ctx.Out)
	fmt.Fprintln(ctx.Out)
	fmt.Fprintf(ctx.Out, ui.Dim("%d env(s), %d project(s) · %s\n"),
		len(envs), len(reg.Projects()), ctx.Cfg.RegistryPath)
	return nil
}

func pickProject(reg *registry.Registry, q string) (string, error) {
	projects := reg.Projects()
	// exact wins
	for _, p := range projects {
		if p == q {
			return p, nil
		}
	}
	var matches []string
	for _, p := range projects {
		if len(p) >= len(q) && p[:len(q)] == q {
			matches = append(matches, p)
		}
	}
	switch len(matches) {
	case 1:
		return matches[0], nil
	case 0:
		return "", fmt.Errorf("no project matching %q", q)
	default:
		return "", fmt.Errorf("%q is ambiguous: %s", q, join(matches, ", "))
	}
}

func machinesSummary(e *registry.Env) string {
	if len(e.Machines) == 0 {
		return ui.Dim("-")
	}
	names := make([]string, len(e.Machines))
	for i, m := range e.Machines {
		names[i] = m.Name
	}
	return join(names, ", ")
}

func servicesSummary(e *registry.Env) string {
	if len(e.Services) == 0 {
		return ui.Dim("-")
	}
	names := make([]string, len(e.Services))
	for i, s := range e.Services {
		names[i] = s.Name
	}
	return join(names, ", ")
}

func providersSummary(e *registry.Env) string {
	seen := map[string]bool{}
	var ps []string
	add := func(p string) {
		if p != "" && !seen[p] {
			seen[p] = true
			ps = append(ps, p)
		}
	}
	for _, m := range e.Machines {
		add(m.Provider)
	}
	for _, s := range e.Services {
		add(s.Provider)
	}
	if len(ps) == 0 {
		return ui.Dim("-")
	}
	return join(ps, ", ")
}

func join(xs []string, sep string) string {
	out := ""
	for i, x := range xs {
		if i > 0 {
			out += sep
		}
		out += x
	}
	return out
}
