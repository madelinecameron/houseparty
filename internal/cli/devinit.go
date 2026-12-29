package cli

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/madelinecameron/houseparty/internal/devkit"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/shellquote"
	"github.com/madelinecameron/houseparty/internal/ui"
	"gopkg.in/yaml.v3"
)

func devInit(ctx *Context, args []string) error {
	fs := flag.NewFlagSet("dev init", flag.ContinueOnError)
	fs.SetOutput(ctx.Err)
	var scaffold devkit.Scaffold
	var shape, project string
	var register bool
	fs.BoolVar(&scaffold.Makefile, "makefile", false, "create a missing Makefile")
	fs.BoolVar(&scaffold.CI, "ci", false, "create a GitHub Actions contract check")
	fs.BoolVar(&register, "register", false, "create a registry dev manifest")
	fs.StringVar(&project, "project", "", "registry project name")
	fs.StringVar(&shape, "shape", string(devkit.ShapeProcess), "process, compose, or hybrid")
	fs.StringVar(&scaffold.Run, "run", "", "command to start the app")
	fs.StringVar(&scaffold.Test, "test", "", "command to test the app")
	fs.IntVar(&scaffold.Port, "port", 8080, "local app port")
	fs.StringVar(&scaffold.Health, "health", "/healthz", "health path")

	dir := ""
	if len(args) > 0 && !strings.HasPrefix(args[0], "-") {
		dir, args = args[0], args[1:]
	}
	if err := fs.Parse(args); err != nil {
		return err
	}
	var makeOptions []string
	fs.Visit(func(f *flag.Flag) {
		switch f.Name {
		case "shape", "run", "test", "port", "health":
			makeOptions = append(makeOptions, "--"+f.Name)
		}
	})
	if !scaffold.Makefile && len(makeOptions) > 0 {
		return fmt.Errorf("use --makefile with %s", strings.Join(makeOptions, ", "))
	}
	if dir == "" && fs.NArg() == 1 {
		dir = fs.Arg(0)
	} else if fs.NArg() > 0 {
		return fmt.Errorf("usage: houseparty dev init [dir] [flags]")
	}
	if dir == "" {
		dir = "."
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	info, err := os.Stat(abs)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return fmt.Errorf("%s is not a directory", abs)
	}
	scaffold.Dir = abs
	scaffold.Shape = devkit.Shape(shape)
	if project == "" {
		project = filepath.Base(abs)
	}

	report, err := devkit.Check(abs)
	if err != nil {
		return err
	}
	keepMakefile := scaffold.Makefile && report.HasMake
	if report.HasMake {
		scaffold.Makefile = false
	} else if scaffold.CI && !scaffold.Makefile {
		return fmt.Errorf("--ci requires an existing Makefile or --makefile")
	}
	if scaffold.Makefile && (scaffold.Shape == devkit.ShapeProcess || scaffold.Shape == devkit.ShapeHybrid) {
		scaffold.Run = promptIfEmpty(ctx, devInitInteractive(ctx), "command to start the app", strings.TrimSpace(scaffold.Run))
	}
	plan, err := devkit.Render(scaffold)
	if err != nil {
		return err
	}

	var manifest []byte
	if register {
		manifest, err = yaml.Marshal(registry.Env{
			Project: project,
			Env:     "dev",
			Dev:     &registry.Dev{Path: abs},
		})
		if err != nil {
			return err
		}
	}

	fmt.Fprintf(ctx.Out, "%s  %s\n", project, ui.Dim(abs))
	if keepMakefile {
		fmt.Fprintln(ctx.Out, "  "+ui.Warn("keeping the existing Makefile"))
	}
	if ctx.DryRun {
		if !scaffold.Makefile {
			printDevInitReport(ctx, report)
		}
		for _, file := range plan.Files {
			if _, err := os.Lstat(filepath.Join(abs, file.Path)); err == nil {
				fmt.Fprintf(ctx.Out, "  would keep %s\n", file.Path)
			} else if os.IsNotExist(err) {
				fmt.Fprintf(ctx.Out, "  would write %s (%d bytes)\n", file.Path, len(file.Content))
			} else {
				return err
			}
		}
		if register {
			fmt.Fprintf(ctx.Out, "  would register %s\n\n%s", filepath.Join(ctx.Cfg.RegistryPath, project, "dev.yaml"), manifest)
		}
		return nil
	}

	written, kept, err := devkit.Write(plan)
	for _, path := range written {
		fmt.Fprintln(ctx.Out, "  "+ui.OK("wrote "+path))
	}
	for _, path := range kept {
		fmt.Fprintln(ctx.Out, "  "+ui.Warn("kept "+path))
	}
	if err != nil {
		return err
	}
	if register {
		if err := registry.CreateManifest(ctx.Cfg.RegistryPath, project, "dev", manifest); err != nil {
			return err
		}
		fmt.Fprintln(ctx.Out, "  "+ui.OK("wrote "+filepath.Join(ctx.Cfg.RegistryPath, project, "dev.yaml")))
	}
	if scaffold.Makefile {
		report, err = devkit.Check(abs)
		if err != nil {
			return err
		}
	}
	printDevInitReport(ctx, report)
	return nil
}

func devInitInteractive(ctx *Context) bool {
	if ctx.In != os.Stdin || !isTTY() {
		return false
	}
	input, err := os.Stdin.Stat()
	if err != nil {
		return false
	}
	null, err := os.Stat(os.DevNull)
	return err != nil || !os.SameFile(input, null)
}

func printDevInitReport(ctx *Context, report devkit.Report) {
	switch {
	case !report.HasMake:
		fmt.Fprintln(ctx.Out, "  "+ui.Warn("no Makefile found. Use --makefile --run '<command>' to create one."))
	case report.Conforms():
		fmt.Fprintln(ctx.Out, "  "+ui.OK("Makefile conforms"))
	default:
		fmt.Fprintln(ctx.Out, "  "+ui.Warn("Makefile needs attention. Run `houseparty dev check --path "+shellquote.Quote(report.Path)+"` for details."))
	}
}
