// Package cli implements the houseparty command-line interface: a small,
// dependency-free command dispatcher plus the individual subcommands.
package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/devkit"
	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/leadtime"
	"github.com/madelinecameron/houseparty/internal/metrics"
	"github.com/madelinecameron/houseparty/internal/notify"
	"github.com/madelinecameron/houseparty/internal/poppybridge"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/secrets"
	"github.com/madelinecameron/houseparty/internal/ui"
)

// Version is set at build time via -ldflags.
var Version = "dev"

// Context carries shared state into each command.
type Context struct {
	Cfg      *config.Config
	In       io.Reader
	Out      io.Writer
	Err      io.Writer
	DryRun   bool
	JSON     bool
	Resolver secrets.Resolver
	Now      func() time.Time
	// PublishDeploy hands a recorded deploy to the fleet. Nil publishes
	// nothing.
	PublishDeploy func(history.Record) error
	// PushMetrics sends a recorded deploy, and what LeadTime measured for it
	// (nil when nothing was), to the metrics store. Nil sends nothing.
	PushMetrics func(history.Record, *leadtime.Report) error
	// PushDrain sends a drain's result to the metrics store. Nil sends nothing.
	PushDrain func(metrics.Drain) error
	// LeadTime measures a successful deploy against its source branch, given
	// the revision the service ran before ("" when unknown). Nil measures
	// nothing.
	LeadTime func(r history.Record, previous string) (*leadtime.Report, error)
	// ChangedFiles lists the files changed between two commits of a GitHub
	// repo, for deploy.migrations of a compose deploy. Nil lists nothing.
	ChangedFiles func(repo, base, head string) ([]string, error)
	// SendShipped announces a successful prod deploy as SHIPPED mail. Nil
	// sends nothing.
	SendShipped func(Shipped) error
	// FleetDeploys lists deploys newer than since from every machine. Nil,
	// or an error, means history reads only this machine's log.
	FleetDeploys func(since time.Duration) ([]history.Record, error)
	// FindWork lists the Mailbox objectives linked to one native reference.
	// Nil means Mailbox is not configured.
	FindWork func(kind, ref string) ([]history.Work, error)
	// SendDeployResult sends one DEPLOY_RESULT message to address when a
	// watch ends. It returns the message ID when available. Nil sends nothing.
	SendDeployResult func(address string, m DeployResult) (string, error)
	// PushWatch sends a watch record to the metrics store. Nil sends nothing.
	PushWatch func(history.Record) error
	// WatchEvery is the pause between probes of deploy --watch. Zero means
	// DefaultWatchEvery.
	WatchEvery time.Duration
	// WatchProbe probes a watched service once. Nil runs its health check.
	WatchProbe func(*registry.Service) error
	// BoxReachable reports whether a service's box answers over ssh. Nil
	// runs `true` there.
	BoxReachable func(*registry.Service) bool
	// HealthWithin and HealthEvery bound the health check after a deploy
	// with rollback. Zero means DefaultHealthWithin and DefaultHealthEvery.
	HealthWithin time.Duration
	HealthEvery  time.Duration

	reg    *registry.Registry // lazily loaded
	regErr error
	// onBoxHost makes boxCommand run on this host instead of over ssh.
	onBoxHost bool
}

// actionRegistry never authorizes an action from a partial registry, even
// when a previous lookup already displayed the usable entries.
func (c *Context) actionRegistry() (*registry.Registry, error) {
	if c.reg == nil && c.regErr == nil {
		c.reg, c.regErr = registry.Load(c.Cfg.RegistryPath)
	}
	if c.regErr != nil {
		return nil, c.regErr
	}
	return c.reg, nil
}

// Registry permits incomplete results for discovery.
func (c *Context) Registry() (*registry.Registry, error) {
	reg, err := c.actionRegistry()
	if err != nil && c.reg != nil && len(c.reg.Envs) > 0 {
		fmt.Fprintln(c.Err, ui.Warn("incomplete registry: "+err.Error()))
		return c.reg, nil
	}
	return reg, err
}

// serviceURL returns a lookup for the base URL of the registry service called
// name.
func (c *Context) serviceURL(name string) func() (string, error) {
	return func() (string, error) {
		reg, err := c.Registry()
		if err != nil {
			return "", err
		}
		return reg.ServiceURL(name)
	}
}

// notifier opens the configured notifier. Mailbox is at MAILBOX_URL or the
// registry's mailbox service.
func (c *Context) notifier() (notify.Notifier, error) {
	return notify.Open(c.Cfg.Notifier, c.serviceURL("mailbox"))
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
	cmdDeploy, cmdHistory, cmdTags, cmdValidate, cmdWorkplaceProtocols, cmdCost, cmdProvenance, cmdFleet, cmdBrief, cmdMCP, cmdConfig, cmdImport,
	cmdDev, cmdVerify,
	cmdPreviews, cmdReap,
	cmdRestartService,
	cmdRestoreService,
	cmdDeployService,
}

// moved records commands that used to exist at the top level, so a stale
// invocation gets the new spelling instead of a Levenshtein guess.
var moved = map[string]string{
	"auth": "dev auth",
}

// Main is the entrypoint. It returns a process exit code.
func Main(args []string) int {
	fs := flag.NewFlagSet("houseparty", flag.ContinueOnError)
	fs.SetOutput(io.Discard)
	var (
		registryPath string
		noColor      = fs.Bool("no-color", false, "disable colored output")
		dryRun       bool
		asJSON       = fs.Bool("json", false, "machine-readable JSON output where supported")
		showVer      = fs.Bool("version", false, "print version and exit")
		help         = fs.Bool("help", false, "show help")
	)
	fs.BoolVar(help, "h", false, "show help")
	fs.Func("registry", "path to the registry directory", func(path string) error {
		if path == "" {
			return errors.New("--registry requires a directory")
		}
		registryPath = path
		return nil
	})

	fs.BoolFunc("dry-run", "print what would run without executing", func(value string) error {
		if value != "true" {
			return errors.New("use --dry-run without a value to preview")
		}
		dryRun = true
		return nil
	})
	globalArgs, rest := splitArgs(args)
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
	if *help {
		// `houseparty <cmd> --help` shows that command's help; bare --help, usage.
		if len(rest) > 0 {
			if c := lookup(rest[0]); c != nil && rest[0] != "help" {
				printCommandHelp(os.Stdout, c)
				return 0
			}
		}
		printUsage(os.Stdout)
		return 0
	}
	if len(rest) == 0 {
		printUsage(os.Stdout)
		return 0
	}

	name, subArgs := rest[0], rest[1:]
	cmd := lookup(name)
	if cmd == nil {
		if to, ok := moved[name]; ok {
			ui.Errorf("%q moved to `houseparty %s`.", name, to)
			fmt.Fprintln(os.Stderr, "try:", ui.Bold("houseparty "+to+" "+strings.Join(subArgs, " ")))
			return 2
		}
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

	passesArgs := name == "run" || (name == "dev" && devRunnerArgs(subArgs))
	if !passesArgs && slices.Contains(subArgs, "--") {
		ui.Errorf("%s does not accept arguments after --", name)
		return 2
	}
	if dryRun && !supportsPreview(cmd.Name, subArgs) {
		ui.Errorf("%s does not support --dry-run with these arguments", cmd.Name)
		return 2
	}
	cfg, err := config.Load(registryPath)
	if err != nil {
		ui.Errorf("%v", err)
		return 1
	}
	ctx := &Context{
		Cfg:      cfg,
		In:       os.Stdin,
		Out:      os.Stdout,
		Err:      os.Stderr,
		DryRun:   dryRun,
		JSON:     *asJSON,
		Resolver: secrets.Default(),
		PublishDeploy: func(r history.Record) error {
			return poppybridge.RecordDeploy(context.Background(), r)
		},
	}
	if poppybridge.Available() {
		ctx.FleetDeploys = func(since time.Duration) ([]history.Record, error) {
			out, err := poppybridge.Deploys(context.Background(), since)
			if err != nil {
				return nil, err
			}
			var records []history.Record
			if err := json.Unmarshal(out, &records); err != nil {
				return nil, fmt.Errorf("poppy deploys: %w", err)
			}
			return records, nil
		}
	}
	// Mailbox is resolved on the first lookup, so commands that never look
	// up work do not load the registry for its URL.
	var mailbox *notify.MailboxNotifier
	ctx.FindWork = func(kind, ref string) ([]history.Work, error) {
		if mailbox == nil {
			mb, err := notify.MailboxFromEnv(ctx.serviceURL("mailbox"))
			if err != nil {
				return nil, err
			}
			mailbox = mb
		}
		deadline, cancel := context.WithTimeout(context.Background(), shipTimeout)
		defer cancel()
		var out struct {
			Work []history.Work `json:"work"`
		}
		err := mailbox.FindWork(deadline, kind, ref, &out)
		return out.Work, err
	}
	ctx.PushMetrics = func(r history.Record, lt *leadtime.Report) error {
		u, err := metrics.URL(ctx.serviceURL("metrics"))
		if err != nil {
			return err
		}
		return metrics.Push(context.Background(), nil, u, r, lt)
	}
	ctx.PushWatch = func(r history.Record) error {
		u, err := metrics.URL(ctx.serviceURL("metrics"))
		if err != nil {
			return err
		}
		return metrics.PushWatch(context.Background(), nil, u, r)
	}
	ctx.PushDrain = func(d metrics.Drain) error {
		u, err := metrics.URL(ctx.serviceURL("metrics"))
		if err != nil {
			return err
		}
		return metrics.PushDrain(context.Background(), nil, u, d)
	}
	ctx.LeadTime = githubLeadTime
	ctx.ChangedFiles = githubChangedFiles
	ctx.SendShipped = ctx.sendShipped
	ctx.SendDeployResult = ctx.sendDeployResult

	if err := cmd.Run(ctx, subArgs); err != nil {
		// An empty message means the command already printed everything useful
		// and only needs the exit code — `dev check` in CI, for instance.
		if err.Error() != "" {
			ui.Errorf("%v", err)
		}
		return exitCode(err)
	}
	return 0
}

func devRunnerArgs(args []string) bool {
	if len(args) == 0 {
		return false
	}
	_, err := devkit.Lookup(args[0])
	return err == nil
}

// Only handlers that plan without side effects may receive --dry-run.
// A new command must explicitly opt in before it can accept the flag.
func supportsPreview(name string, args []string) bool {
	switch name {
	case "join", "run", "deploy", "deploy-service", "restore-service", "restart-service", "provenance", "find", "ls", "validate", "previews", "tags", "history":
		return true
	case "config":
		return len(args) == 0
	case "dev":
		return devRunnerArgs(args) || (len(args) > 0 && (args[0] == "init" || args[0] == "list" || args[0] == "contract"))
	case "import":
		return !slices.Contains(args, "--apply")
	case "verify":
		return !slices.Contains(args, "--sweep") && !slices.Contains(args, "-sweep")
	case "reap":
		return !slices.Contains(args, "--execute")
	}
	return false
}

// ExitError carries a specific process exit code out of a command. A nil Err
// means the command already printed everything it had to say.
type ExitError struct {
	Code int
	Err  error
}

func (e *ExitError) Error() string {
	if e.Err == nil {
		return ""
	}
	return e.Err.Error()
}

func (e *ExitError) Unwrap() error { return e.Err }

// exitCode is the process exit code for an error a command returned.
func exitCode(err error) int {
	var ee *ExitError
	if errors.As(err, &ee) {
		return ee.Code
	}
	return 1
}

// globalBoolFlags are the value-less global flags, recognized in either
// position. --registry (which takes a value) is handled separately.
var globalBoolFlags = map[string]bool{
	"-json": true, "--json": true,
	"-no-color": true, "--no-color": true,
	"-dry-run": true, "--dry-run": true,
	"-version": true, "--version": true,
	"-help": true, "--help": true, "-h": true,
}

// splitArgs separates global flags from the subcommand and its positional args.
// A global flag is recognized in either position — before OR after the
// subcommand — so both `houseparty --json ls` and the documented
// `houseparty ls --json` work. Only known global flags are reclassified; every
// other token (positional args, a "--" terminator and everything after it,
// unknown flags) is preserved in order for the subcommand, so `run`'s own
// "--" passthrough is untouched.
func splitArgs(args []string) (global, rest []string) {
	terminated := false // once we see "--", the rest is the subcommand's verbatim
	for i := 0; i < len(args); i++ {
		a := args[i]
		if terminated {
			rest = append(rest, a)
			continue
		}
		switch {
		case a == "--":
			terminated = true
			rest = append(rest, a)
		case a == "-registry" || a == "--registry":
			global = append(global, a)
			if i+1 < len(args) && !strings.HasPrefix(args[i+1], "-") {
				i++
				global = append(global, args[i])
			} else {
				// An absent path must not absorb the next global flag.
				global = append(global, "")
			}
		case strings.HasPrefix(a, "-registry=") || strings.HasPrefix(a, "--registry="):
			global = append(global, a)
		case strings.HasPrefix(a, "--dry-run=") || strings.HasPrefix(a, "-dry-run="):
			global = append(global, a)
		case globalBoolFlags[a]:
			global = append(global, a)
		default:
			rest = append(rest, a)
		}
	}
	return global, rest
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
	fmt.Fprintln(w, "  --dry-run         preview supported commands without changing state")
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
