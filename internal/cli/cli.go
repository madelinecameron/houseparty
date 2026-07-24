// Package cli implements the houseparty command-line interface: a small,
// dependency-free command dispatcher plus the individual subcommands.
package cli

import (
	"flag"
	"fmt"
	"io"
	"os"
	"sort"
	"strings"

	"houseparty/internal/config"
	"houseparty/internal/registry"
	"houseparty/internal/secrets"
	"houseparty/internal/ui"
)

// Version is set at build time via -ldflags.
var Version = "dev"

// Context carries shared state into each command.
type Context struct {
	Cfg      *config.Config
	Out      io.Writer
	Err      io.Writer
	DryRun   bool
	JSON     bool
	Resolver secrets.Resolver

	reg *registry.Registry // lazily loaded
}

// Registry loads (once) and returns the parsed registry. A load error that
// still produced some envs is surfaced as a warning, not a hard failure, so a
// single malformed manifest doesn't block work on the rest.
func (c *Context) Registry() (*registry.Registry, error) {
	if c.reg != nil {
		return c.reg, nil
	}
	reg, err := registry.Load(c.Cfg.RegistryPath)
	if err != nil {
		if reg == nil || len(reg.Envs) == 0 {
			return nil, err
		}
		fmt.Fprintln(c.Err, ui.Warn(err.Error()))
	}
	c.reg = reg
	return reg, nil
}

// Command is one subcommand.
type Command struct {
	Name  string
	Args  string // usage args, e.g. "<project> <env> [service]"
	Short string
	Long  string
	Run   func(ctx *Context, args []string) error
}

var commands = []*Command{
	cmdFind, cmdJoin, cmdLs, cmdRun, cmdStatus, cmdRegister,
	cmdDeploy, cmdInit, cmdTags, cmdValidate, cmdMCP, cmdConfig,
}

// Main is the entrypoint. It returns a process exit code.
func Main(args []string) int {
	fs := flag.NewFlagSet("houseparty", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var (
		registryPath = fs.String("registry", "", "path to the registry directory")
		noColor      = fs.Bool("no-color", false, "disable colored output")
		dryRun       = fs.Bool("dry-run", false, "print what would run without executing")
		asJSON       = fs.Bool("json", false, "machine-readable JSON output where supported")
		showVer      = fs.Bool("version", false, "print version and exit")
		help         = fs.Bool("help", false, "show help")
	)
	fs.BoolVar(help, "h", false, "show help")

	// Split global flags (before the subcommand) from subcommand args.
	globalArgs, rest := splitArgs(args)
	// Global modifier flags may also trail the subcommand and its positional
	// args (e.g. `houseparty join acme prod --dry-run`); pull those out too so
	// they work in either position.
	if len(rest) > 1 {
		cmd := rest[0]
		trailing, subArgs := extractModifiers(rest[1:])
		globalArgs = append(globalArgs, trailing...)
		rest = append([]string{cmd}, subArgs...)
	}
	if err := fs.Parse(globalArgs); err != nil {
		ui.Errorf("%v", err)
		return 2
	}
	if *noColor {
		ui.SetColor(false)
	}
	if *showVer {
		fmt.Println("houseparty", Version)
		return 0
	}
	if len(rest) == 0 || *help {
		printUsage(os.Stdout)
		return 0
	}

	name, subArgs := rest[0], rest[1:]
	cmd := lookup(name)
	if cmd == nil {
		ui.Errorf("unknown command %q. Run `houseparty help` for usage.", name)
		if s := suggest(name); s != "" {
			fmt.Fprintln(os.Stderr, "did you mean:", ui.Bold(s))
		}
		return 2
	}
	if name == "help" {
		// `help <command>` shows that command's help; bare `help` shows usage.
		if len(subArgs) >= 1 {
			if c := lookup(subArgs[0]); c != nil && subArgs[0] != "help" {
				printCommandHelp(os.Stdout, c)
				return 0
			}
		}
		printUsage(os.Stdout)
		return 0
	}

	cfg, err := config.Load(*registryPath)
	if err != nil {
		ui.Errorf("%v", err)
		return 1
	}
	ctx := &Context{
		Cfg:      cfg,
		Out:      os.Stdout,
		Err:      os.Stderr,
		DryRun:   *dryRun,
		JSON:     *asJSON,
		Resolver: secrets.Default(),
	}

	// Per-command help.
	if len(subArgs) == 1 && (subArgs[0] == "-h" || subArgs[0] == "--help") {
		printCommandHelp(os.Stdout, cmd)
		return 0
	}

	if err := cmd.Run(ctx, subArgs); err != nil {
		ui.Errorf("%v", err)
		return 1
	}
	return 0
}

// splitArgs separates leading global flags from the subcommand and its args.
// Everything up to the first non-flag token is global.
func splitArgs(args []string) (global, rest []string) {
	i := 0
	for i < len(args) {
		a := args[i]
		if a == "--" {
			i++
			break
		}
		if strings.HasPrefix(a, "-") {
			global = append(global, a)
			// --registry takes a value as a separate token.
			if (a == "-registry" || a == "--registry") && i+1 < len(args) {
				i++
				global = append(global, args[i])
			}
			i++
			continue
		}
		break
	}
	rest = args[i:]
	return global, rest
}

// extractModifiers pulls position-independent global flags (--dry-run, --json,
// --no-color, --registry) out of a subcommand's arguments so they work whether
// they lead the command line or trail its positional args. Scanning stops at a
// "--" separator, so a remote command (e.g. `run svc -- cmd --json`) keeps its
// own flags intact. Terminal flags like --help/-h/--version are deliberately
// left in place so per-command help continues to work.
func extractModifiers(args []string) (global, rest []string) {
	for i := 0; i < len(args); i++ {
		a := args[i]
		if a == "--" {
			rest = append(rest, args[i:]...)
			break
		}
		switch {
		case a == "-registry" || a == "--registry":
			global = append(global, a)
			if i+1 < len(args) {
				i++
				global = append(global, args[i])
			}
		case strings.HasPrefix(a, "--registry=") || strings.HasPrefix(a, "-registry="):
			global = append(global, a)
		case isModifierFlag(a):
			global = append(global, a)
		default:
			rest = append(rest, a)
		}
	}
	return global, rest
}

func isModifierFlag(a string) bool {
	switch a {
	case "-no-color", "--no-color", "-dry-run", "--dry-run", "-json", "--json":
		return true
	}
	return false
}

func lookup(name string) *Command {
	if name == "help" {
		return &Command{Name: "help", Run: func(*Context, []string) error { return nil }}
	}
	for _, c := range commands {
		if c.Name == name {
			return c
		}
	}
	return nil
}

func suggest(name string) string {
	best, bestD := "", 99
	for _, c := range commands {
		d := lev(name, c.Name)
		if d < bestD {
			best, bestD = c.Name, d
		}
	}
	if bestD <= 3 {
		return best
	}
	return ""
}

func printUsage(w io.Writer) {
	fmt.Fprintln(w, ui.Bold("houseparty")+" — unify and operate your dev/prod infra over Tailscale")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Usage: houseparty [global flags] <command> [args]")
	fmt.Fprintln(w)
	fmt.Fprintln(w, ui.Bold("Commands:"))
	sorted := append([]*Command(nil), commands...)
	sort.Slice(sorted, func(i, j int) bool { return sorted[i].Name < sorted[j].Name })
	for _, c := range sorted {
		fmt.Fprintf(w, "  %-10s %s\n", c.Name, c.Short)
	}
	fmt.Fprintln(w)
	fmt.Fprintln(w, ui.Bold("Global flags:"))
	fmt.Fprintln(w, "  --registry PATH   registry directory (default: ./registry or ~/.houseparty/registry)")
	fmt.Fprintln(w, "  --json            machine-readable output (find, ls, status)")
	fmt.Fprintln(w, "  --dry-run         print commands without executing (join, deploy, init)")
	fmt.Fprintln(w, "  --no-color        disable ANSI color")
	fmt.Fprintln(w, "  --version         print version")
	fmt.Fprintln(w)
	fmt.Fprintln(w, "Run `houseparty <command> --help` for command details.")
}

func printCommandHelp(w io.Writer, c *Command) {
	fmt.Fprintf(w, "%s — %s\n\n", ui.Bold("houseparty "+c.Name), c.Short)
	fmt.Fprintf(w, "Usage: houseparty %s %s\n", c.Name, c.Args)
	if c.Long != "" {
		fmt.Fprintln(w)
		fmt.Fprintln(w, strings.TrimRight(c.Long, "\n"))
	}
}

// lev is a tiny Levenshtein for command suggestions.
func lev(a, b string) int {
	prev := make([]int, len(b)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(a); i++ {
		cur := make([]int, len(b)+1)
		cur[0] = i
		for j := 1; j <= len(b); j++ {
			cost := 1
			if a[i-1] == b[j-1] {
				cost = 0
			}
			cur[j] = min(prev[j]+1, min(cur[j-1]+1, prev[j-1]+cost))
		}
		prev = cur
	}
	return prev[len(b)]
}
