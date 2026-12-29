package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/devkit"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/ui"
)

var cmdDev = &Command{
	Name:  "dev",
	Args:  "<verb> [project] [-- extra args]",
	Short: "Drive a project's local development environment",
	Long: `Run the development contract against a project's working copy. The registry
says where the checkout is; the repository's own Makefile says what starting it
means, so nothing here needs to know whether a project is Compose, uv, dotnet or
Expo underneath.

  houseparty dev up pantry          # start it, blocking until it is usable
  houseparty dev url pantry         # where did it land
  houseparty dev logs pantry        # recent output, bounded
  houseparty dev status pantry      # is it up (exit code is the answer)
  houseparty dev down pantry        # stop it, keeping the data

  houseparty dev list               # every project with a working copy
  houseparty dev contract           # what the verbs mean and must guarantee
  houseparty dev check [project]    # does this repo conform (--run to exercise it)
  houseparty dev check --path .     # ...or any directory, no registry needed
  houseparty dev init [dir]         # check a working copy's Makefile
  houseparty dev init [dir] --makefile --run 'command'

Init flags:
  --makefile  create a Makefile if one is missing
  --shape     process (default), compose, or hybrid
  --run       start command for a process or hybrid Makefile
  --test      test command for a generated Makefile
  --port      local app port (default: 8080)
  --health    health path (default: /healthz)
  --ci        create a GitHub Actions contract check
  --register  create a registry manifest for the working copy
  --project   registry project name (defaults to the directory name)

With no project, a verb applies to the project whose working copy contains the
current directory.`,
	Run: runDev,
}

func runDev(ctx *Context, args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: houseparty dev <verb> [project]; try `houseparty dev contract`")
	}
	verb, rest := args[0], args[1:]

	switch verb {
	case "contract":
		fmt.Fprint(ctx.Out, devkit.Explain())
		return nil
	case "list":
		return devList(ctx)
	case "check":
		return devCheck(ctx, rest)
	case "init":
		return devInit(ctx, rest)
	}

	if _, err := devkit.Lookup(verb); err != nil {
		return err
	}

	name, extra := splitDashDash(rest)
	env, err := devEnvFor(ctx, name)
	if err != nil {
		return err
	}
	dir, err := devDir(ctx, env)
	if err != nil {
		return err
	}

	argv := append([]string{verb}, extra...)
	if ctx.DryRun {
		fmt.Fprintf(ctx.Out, "%s %s   (in %s)\n", env.Dev.RunnerOrDefault(), strings.Join(argv, " "), dir)
		return nil
	}

	fmt.Fprintf(ctx.Err, "%s\n", ui.Dim(fmt.Sprintf("→ %s %s in %s", env.Dev.RunnerOrDefault(), verb, dir)))
	cmd := exec.Command(env.Dev.RunnerOrDefault(), argv...)
	cmd.Dir = dir
	cmd.Stdin, cmd.Stdout, cmd.Stderr = os.Stdin, ctx.Out, ctx.Err
	if err := cmd.Run(); err != nil {
		// The exit code is the contract's answer for `status`, so it is passed
		// through rather than dressed up as a houseparty failure.
		return fmt.Errorf("%s %s: %w", env.Dev.RunnerOrDefault(), verb, err)
	}
	return nil
}

// devEnvFor finds the env carrying a dev block, either by project name or by
// which working copy contains the current directory.
func devEnvFor(ctx *Context, name []string) (*registry.Env, error) {
	if len(name) > 1 || (len(name) == 1 && strings.TrimSpace(name[0]) == "") {
		return nil, fmt.Errorf("provide at most one nonempty development project name")
	}
	reg, err := ctx.actionRegistry()
	if err != nil {
		return nil, err
	}

	if len(name) > 0 {
		project := name[0]
		var match *registry.Env
		var withoutDev []string
		for _, e := range reg.Envs {
			if e.Project != project {
				continue
			}
			if e.Dev != nil {
				if match != nil {
					return nil, fmt.Errorf("project %q matches more than one working copy", project)
				}
				match = e
				continue
			}
			withoutDev = append(withoutDev, e.Env)
		}
		if match != nil {
			return match, nil
		}
		if len(withoutDev) > 0 {
			return nil, fmt.Errorf("%s has no dev block (envs: %s); add one naming the working copy",
				project, strings.Join(withoutDev, ", "))
		}
		return nil, fmt.Errorf("no project %q in the registry", project)
	}

	cwd, err := os.Getwd()
	if err != nil {
		return nil, err
	}
	if env, err := envContaining(ctx, reg, cwd); env != nil || err != nil {
		return env, err
	}
	return nil, fmt.Errorf("no project named, and %s is not inside any registered working copy", cwd)
}

// envContaining returns the env whose working copy contains dir, preferring the
// deepest match so a repository nested inside another resolves to itself.
func envContaining(ctx *Context, reg *registry.Registry, dir string) (*registry.Env, error) {
	var best *registry.Env
	var tied bool
	bestLen := -1
	for _, e := range reg.Envs {
		if e.Dev == nil {
			continue
		}
		root, err := devDir(ctx, e)
		if err != nil {
			continue
		}
		rel, err := filepath.Rel(root, dir)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			continue
		}
		if len(root) > bestLen {
			best, bestLen, tied = e, len(root), false
		} else if len(root) == bestLen {
			tied = true
		}
	}
	if tied {
		return nil, fmt.Errorf("more than one working copy matches %s. Specify a project", dir)
	}
	return best, nil
}

// devDir resolves a dev block's path: `~` expanded, relative paths taken
// against the registry root so a manifest can point at a sibling checkout.
func devDir(ctx *Context, env *registry.Env) (string, error) {
	if env.Dev == nil || strings.TrimSpace(env.Dev.Path) == "" {
		return "", fmt.Errorf("%s/%s has a dev block with no path", env.Project, env.Env)
	}
	p := env.Dev.Path
	if strings.HasPrefix(p, "~") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(ctx.Cfg.RegistryPath, p)
	}
	return filepath.Clean(p), nil
}

func devList(ctx *Context) error {
	reg, err := ctx.Registry()
	if err != nil {
		return err
	}
	type row struct {
		Project string   `json:"project"`
		Env     string   `json:"env"`
		Path    string   `json:"path"`
		Present bool     `json:"present"`
		Conform bool     `json:"conforms"`
		Missing []string `json:"missing,omitempty"`
	}
	var rows []row
	for _, e := range reg.Envs {
		if e.Dev == nil {
			continue
		}
		dir, err := devDir(ctx, e)
		if err != nil {
			continue
		}
		r := row{Project: e.Project, Env: e.Env, Path: dir}
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			r.Present = true
			if rep, err := devkit.Check(dir); err == nil {
				r.Conform, r.Missing = rep.Conforms(), rep.Missing
			}
		}
		rows = append(rows, r)
	}

	if ctx.JSON {
		enc := json.NewEncoder(ctx.Out)
		enc.SetIndent("", "  ")
		return enc.Encode(rows)
	}
	if len(rows) == 0 {
		fmt.Fprintln(ctx.Out, "no project in the registry has a dev block yet")
		return nil
	}
	for _, r := range rows {
		mark := ui.Green("✓")
		note := ""
		switch {
		case !r.Present:
			mark, note = ui.Red("✘"), "  no working copy at that path"
		case !r.Conform:
			mark = ui.Yellow("⚠")
			note = "  missing: " + strings.Join(r.Missing, ", ")
			if len(r.Missing) == 0 {
				note = "  does not conform"
			}
		}
		fmt.Fprintf(ctx.Out, "%s %-22s %s%s\n", mark, r.Project, ui.Dim(r.Path), note)
	}
	return nil
}

func devCheck(ctx *Context, args []string) error {
	exercise := false
	path := ""
	var name []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "--run" || a == "-run":
			exercise = true
		case a == "--path" || a == "-path":
			if i+1 < len(args) {
				path = args[i+1]
				i++
			}
		case strings.HasPrefix(a, "--path="):
			path = strings.TrimPrefix(a, "--path=")
		default:
			name = append(name, a)
		}
	}

	// --path checks a directory directly, with no registry involved. That is
	// what makes this usable as a CI gate in the 80-odd repositories that have
	// no dev block yet — and a gate only those repos can run is a gate that
	// never gets adopted.
	label := ""
	dir := path
	if dir == "" {
		env, err := devEnvFor(ctx, name)
		if err != nil {
			return err
		}
		if dir, err = devDir(ctx, env); err != nil {
			return err
		}
		label = env.Project
	} else {
		abs, err := filepath.Abs(dir)
		if err != nil {
			return err
		}
		dir = abs
		label = filepath.Base(dir)
	}

	rep, err := devkit.Check(dir)
	if err != nil {
		return err
	}

	fmt.Fprintf(ctx.Out, "%s  %s\n", label, ui.Dim(dir))
	if !rep.HasMake {
		fmt.Fprintln(ctx.Out, "  "+ui.Bad("no Makefile — nothing here answers the contract"))
		return errConform
	}
	if len(rep.Missing) > 0 {
		fmt.Fprintln(ctx.Out, "  "+ui.Bad("missing verbs: "+strings.Join(rep.Missing, ", ")))
	}
	for _, f := range rep.Findings {
		fmt.Fprintln(ctx.Out, "  "+ui.Warn(f.Verb+": "+f.What))
		fmt.Fprintf(ctx.Out, "      %s\n", ui.Dim(f.Why))
	}
	if rep.Conforms() {
		fmt.Fprintln(ctx.Out, "  "+ui.OK("declares the contract"))
	}

	if !exercise {
		if !rep.Conforms() {
			return errConform
		}
		fmt.Fprintf(ctx.Out, "  %s\n", ui.Dim("static check only — `--run` starts it and checks it really came up"))
		return nil
	}

	fmt.Fprintf(ctx.Out, "\n  exercising the contract (this starts and stops real services)\n")
	results, err := devkit.CheckBehaviour(dir, 5*time.Minute)
	if err != nil {
		return err
	}
	failed := false
	for _, r := range results {
		mark := ui.Green("✓")
		if !r.OK {
			mark, failed = ui.Red("✘"), true
		}
		fmt.Fprintf(ctx.Out, "  %s %-7s %-56s %s\n", mark, r.Verb, r.Exercise, ui.Dim(r.Took.Round(time.Millisecond).String()))
		if r.Detail != "" {
			for _, line := range strings.Split(r.Detail, "\n") {
				fmt.Fprintf(ctx.Out, "      %s\n", ui.Dim(line))
			}
		}
	}
	if failed || !rep.Conforms() {
		return errConform
	}
	return nil
}

// errConform is returned so `dev check` exits non-zero in CI without printing a
// second error line over output that already explained itself.
var errConform = &silentError{}

type silentError struct{}

func (e *silentError) Error() string { return "" }
