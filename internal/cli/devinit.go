package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/madelinecameron/houseparty/internal/devkit"
	"github.com/madelinecameron/houseparty/internal/ui"
)

// devInit scaffolds the contract into a repository.
//
// It generates the Makefile, the CI gate, the registry entry and the stack
// hint — and never application code. A template that scaffolds a server with a
// router, an ORM and a logging setup is wrong within months and then keeps
// generating stale code that gets copied forward; an agent writes a better and
// more current one in seconds. What an agent cannot infer is the conventions,
// and those are precisely what this writes: the Makefile fixes how the
// repository is run, ARCHITECTURE_HINT.md fixes what it is built out of.
func devInit(ctx *Context, args []string) error {
	pos, flags := splitFlags(args)

	dir := "."
	if len(pos) > 0 {
		dir = pos[0]
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
		return fmt.Errorf("%s is not a directory", abs)
	}

	s, notes := devkit.Infer(abs)
	s.Dir = abs

	if v := flags["shape"]; v != "" {
		s.Shape = devkit.Shape(v)
		notes = append(notes, "shape overridden to "+v)
	}
	if v := flags["port"]; v != "" {
		if n, err := strconv.Atoi(v); err == nil {
			s.Port = n
		}
	}
	if v := flags["health"]; v != "" {
		s.Health = v
	}
	if v := flags["run"]; v != "" {
		s.Run = v
	}
	if v := flags["test"]; v != "" {
		s.Test = v
	}
	if v := flags["signup"]; v != "" {
		s.Signup = v
	}
	s.Project = flags["project"]
	if s.Project == "" {
		s.Project = filepath.Base(abs)
	}
	s.Force = flags["force"] == "true"

	plan, err := devkit.Render(s)
	if err != nil {
		return err
	}

	fmt.Fprintf(ctx.Out, "%s  %s\n\n", s.Project, ui.Dim(abs))
	fmt.Fprintf(ctx.Out, "  shape  %s\n  port   %d\n  health %s\n", s.Shape, s.Port, s.Health)
	if s.Shape != devkit.ShapeCompose {
		fmt.Fprintf(ctx.Out, "  run    %s\n", s.Run)
	}
	fmt.Fprintf(ctx.Out, "  test   %s\n\n", s.Test)

	for _, n := range notes {
		fmt.Fprintf(ctx.Out, "  %s\n", ui.Dim("· "+n))
	}
	if len(notes) > 0 {
		fmt.Fprintln(ctx.Out)
	}

	if ctx.DryRun {
		fmt.Fprintln(ctx.Out, "  would write:")
		for _, f := range plan.Files {
			fmt.Fprintf(ctx.Out, "    %s (%d bytes)\n", rel(abs, f.Path), f.Bytes)
		}
		if s.Project != "" {
			fmt.Fprintf(ctx.Out, "\n  and this manifest, for %s:\n\n", ui.Dim("<registry>/"+s.Project+"/dev.yaml"))
			for _, line := range strings.Split(strings.TrimRight(devkit.Manifest(s), "\n"), "\n") {
				fmt.Fprintf(ctx.Out, "    %s\n", line)
			}
		}
		return nil
	}

	done, err := devkit.Write(plan, s.Force)
	if err != nil {
		return err
	}
	for _, f := range done.Files {
		fmt.Fprintln(ctx.Out, "  "+ui.OK("wrote "+rel(abs, f.Path)))
	}
	for _, sk := range done.Skipped {
		fmt.Fprintln(ctx.Out, "  "+ui.Warn("kept "+rel(abs, sk)))
	}

	// The registry entry is written only on request. It lives outside the
	// repository, so writing it as a side effect of scaffolding would edit
	// something the user did not point at.
	if flags["register"] == "true" {
		path := filepath.Join(ctx.Cfg.RegistryPath, s.Project, "dev.yaml")
		if _, err := os.Stat(path); err == nil && !s.Force {
			fmt.Fprintln(ctx.Out, "  "+ui.Warn("kept "+path+" (exists; --force to overwrite)"))
		} else {
			if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
				return err
			}
			if err := os.WriteFile(path, []byte(devkit.Manifest(s)), 0o644); err != nil {
				return err
			}
			fmt.Fprintln(ctx.Out, "  "+ui.OK("wrote "+path))
		}
	} else {
		fmt.Fprintf(ctx.Out, "  %s\n", ui.Dim("· --register also writes the registry dev block, so `houseparty dev up "+s.Project+"` works"))
	}

	for _, n := range done.Notes {
		fmt.Fprintf(ctx.Out, "\n  %s\n", ui.Warn(n))
	}

	// Checking what was just generated closes the loop: the scaffolder's whole
	// justification is that it produces conformant repositories, so it should
	// prove that rather than assert it.
	rep, err := devkit.Check(abs)
	if err == nil {
		fmt.Fprintln(ctx.Out)
		if rep.Conforms() {
			fmt.Fprintln(ctx.Out, "  "+ui.OK("conforms"))
		} else {
			fmt.Fprintln(ctx.Out, "  "+ui.Warn("does not conform yet — `houseparty dev check` for why"))
		}
	}
	return nil
}

func rel(base, path string) string {
	if r, err := filepath.Rel(base, path); err == nil && !strings.HasPrefix(r, "..") {
		return r
	}
	return path
}
