package cli

import (
	"context"
	"crypto/rand"
	"fmt"
	"os"
	"os/signal"
	"path/filepath"
	"sort"
	"strings"
	"syscall"
	"time"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/leadtime"
	"github.com/madelinecameron/houseparty/internal/poppybridge"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/verify"
)

var cmdVerify = &Command{
	Name:  "verify",
	Args:  verifyUsage,
	Short: "Run a checkout's make verify against its own database, ports and dev secrets",
	Long: `Run from inside a checkout or worktree. verify creates an empty Postgres
database owned by this machine's role (from secret/fleet/postgres/<machine>
#database_url), picks free ports, resolves the dev manifest's env and secrets,
and runs ` + "`make verify`" + ` (or ` + "`make verify-full`" + ` with --full) with them in the
child's environment only. The database is dropped on every exit path.

  houseparty verify                          # find the project from origin
  houseparty verify --full gpt-dresser web   # name the project and service
  houseparty verify --full --status owner/repo@<sha>
  houseparty verify --sweep                  # drop old leftover databases

With no project, the checkout's origin remote is matched against source.repo
of each dev manifest's services, then the checkout's directory name against
the basename of dev.path. Only the dev manifest is ever used.

DATABASE_URL, PORT and every variable in the manifest's dev.ports are set per
run and win over the manifest and the inherited environment. Results stay in
.verify/; the path of .verify/summary.md is printed.

verify prints the HEAD commit and its tree. With --status it refuses a dirty
tree, then writes a GitHub commit status on <sha>: context verify/full (with
--full) or verify, description tree=<tree of the tested HEAD>, state success
or failure. No status is written when verify itself fails.

Exit codes: make's own code; 70 when verify could not set up, tear down or
write its status; 128+n when stopped by signal n. At most 3 runs go at once
per machine; the rest wait.

The sweep runs at the start of every verify, and alone with --sweep. It drops
only databases owned by the connecting role, named like a verify database,
older than 6 hours and with no live session. It refuses to run as a superuser.

How it differs from its neighbours:
  houseparty validate       parses the registry; runs nothing in a repo
  houseparty dev check      checks a repo has the dev contract (--run tries it)
  houseparty dev test       runs ` + "`make test`" + ` in the registered working copy,
                            against whatever database that copy is set up for
  .claude/verify.json       what an agent session runs to check its own work
                            locally; verify is the isolated, recorded run`,
	Run: runVerify,
}

const verifyUsage = "[--full] [--status <owner/repo>@<sha>] [project [service]] | --sweep"

// Seams for tests.
var (
	verifyGit     checkoutGit         = verify.ExecGit{}
	verifyRunner  verify.Runner       = verify.ExecRunner{}
	verifyPorts   verify.Ports        = verify.LocalPorts{}
	verifyStatus  verify.StatusWriter = verify.GHStatus
	verifyConnect                     = verify.Connect
	verifyMachine                     = poppybridge.MachineName
	verifyGetwd                       = os.Getwd
)

type checkoutGit interface {
	verify.Git
	TopLevel(dir string) (string, error)
	Origin(dir string) (string, error)
}

type verifyArgs struct {
	full       bool
	sweep      bool
	status     *verify.Target
	positional []string
}

func parseVerifyArgs(args []string) (verifyArgs, error) {
	var a verifyArgs
	for i := 0; i < len(args); i++ {
		switch arg := args[i]; {
		case arg == "--full" || arg == "-full":
			a.full = true
		case arg == "--sweep" || arg == "-sweep":
			a.sweep = true
		case arg == "--status" || arg == "-status":
			if i+1 >= len(args) {
				return a, fmt.Errorf("--status needs <owner/repo>@<sha>")
			}
			i++
			t, err := verify.ParseTarget(args[i])
			if err != nil {
				return a, err
			}
			a.status = &t
		case strings.HasPrefix(arg, "--status="):
			t, err := verify.ParseTarget(strings.TrimPrefix(arg, "--status="))
			if err != nil {
				return a, err
			}
			a.status = &t
		case strings.HasPrefix(arg, "-"):
			return a, fmt.Errorf("unknown flag %s", arg)
		default:
			a.positional = append(a.positional, arg)
		}
	}
	if len(a.positional) > 2 {
		return a, fmt.Errorf("usage: houseparty verify %s", verifyUsage)
	}
	if a.sweep && (a.full || a.status != nil || len(a.positional) > 0) {
		return a, fmt.Errorf("--sweep takes no other arguments")
	}
	return a, nil
}

func setupFailure(err error) error {
	return &ExitError{Code: verify.ExitSetup, Err: err}
}

func runVerify(ctx *Context, args []string) error {
	a, err := parseVerifyArgs(args)
	if err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if a.sweep {
		return verifySweep(ctx)
	}

	cwd, err := verifyGetwd()
	if err != nil {
		return setupFailure(err)
	}
	top, err := verifyGit.TopLevel(cwd)
	if err != nil {
		return setupFailure(fmt.Errorf("not inside a git checkout: %w", err))
	}
	if a.status != nil {
		dirty, err := verifyGit.Dirty(top)
		if err != nil {
			return setupFailure(err)
		}
		if dirty {
			return setupFailure(fmt.Errorf("the checkout has uncommitted changes or untracked files; --status needs a clean tree"))
		}
	}
	origin, err := verifyGit.Origin(top)
	if err != nil {
		return setupFailure(err)
	}
	reg, err := ctx.actionRegistry()
	if err != nil {
		return setupFailure(err)
	}
	env, svc, err := verifyLookup(reg, origin, top, a.positional)
	if err != nil {
		return setupFailure(err)
	}

	var portVars []string
	if env.Dev != nil {
		portVars = env.Dev.Ports
	}
	svcName := "(none)"
	if svc != nil {
		svcName = svc.Name
	}
	if ctx.DryRun {
		fmt.Fprintf(ctx.Out, "project %s, service %s\n%s %s   (in %s, ports PORT %s)\n",
			env.Project, svcName, env.Dev.RunnerOrDefault(), verify.MakeTarget(a.full), top, strings.Join(portVars, " "))
		return nil
	}
	fmt.Fprintf(ctx.Err, "verify %s/%s in %s\n", env.Project, svcName, top)

	sigs := make(chan os.Signal, 2)
	signal.Notify(sigs, syscall.SIGINT, syscall.SIGTERM)
	defer signal.Stop(sigs)

	now := ctx.Now
	if now == nil {
		now = time.Now
	}
	code, err := verify.Run(context.Background(), verify.Options{
		Dir:      top,
		Project:  env.Project,
		Full:     a.full,
		Status:   a.status,
		Runner:   env.Dev.RunnerOrDefault(),
		PortVar:  portVars,
		Manifest: func() (map[string]string, error) { return verifyManifestEnv(ctx, svc) },
	}, verify.Deps{
		Out:         ctx.Out,
		Err:         ctx.Err,
		Now:         now,
		Rand:        rand.Reader,
		Git:         verifyGit,
		Ports:       verifyPorts,
		Runner:      verifyRunner,
		Connect:     func(c context.Context) (verify.Admin, string, error) { return verifyAdmin(ctx, c) },
		WriteStatus: verifyStatus,
		Acquire: verify.Slots{
			Dir: filepath.Join(config.ConfigDir(), "verify"),
			N:   verify.MaxConcurrent,
		}.Acquire,
		Environ: os.Environ(),
		Signals: sigs,
	})
	if code == 0 {
		return nil
	}
	return &ExitError{Code: code, Err: err}
}

func verifySweep(ctx *Context) error {
	admin, _, err := verifyAdmin(ctx, context.Background())
	if err != nil {
		return setupFailure(err)
	}
	defer admin.Close()
	dropped, err := verify.Sweep(context.Background(), admin, time.Now())
	for _, name := range dropped {
		fmt.Fprintln(ctx.Out, "dropped", name)
	}
	if err != nil {
		return setupFailure(err)
	}
	if len(dropped) == 0 {
		fmt.Fprintln(ctx.Out, "nothing to sweep")
	}
	return nil
}

// verifyAdmin connects with this machine's own Postgres role.
func verifyAdmin(ctx *Context, c context.Context) (verify.Admin, string, error) {
	machine := verifyMachine()
	if machine == "" {
		return nil, "", fmt.Errorf("cannot tell which machine this is")
	}
	pointer := "vault://secret/fleet/postgres/" + machine + "#database_url"
	url, err := ctx.Resolver.Resolve(pointer)
	if err != nil {
		return nil, "", fmt.Errorf("%s: %w", pointer, err)
	}
	admin, err := verifyConnect(c, url)
	if err != nil {
		return nil, "", fmt.Errorf("connect as the role in %s: %w", pointer, err)
	}
	return admin, url, nil
}

// verifyManifestEnv resolves a service's env and secrets maps; secrets win
// over env on a clash.
func verifyManifestEnv(ctx *Context, svc *registry.Service) (map[string]string, error) {
	out := map[string]string{}
	if svc == nil {
		return out, nil
	}
	for k, v := range svc.Env {
		out[k] = v
	}
	for k, p := range svc.Secrets {
		v, err := ctx.Resolver.Resolve(p)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		out[k] = v
	}
	return out, nil
}

func sameRepo(a, b string) bool {
	if a == "" || b == "" {
		return false
	}
	ga, okA := leadtime.GitHubRepo(a)
	gb, okB := leadtime.GitHubRepo(b)
	if okA && okB {
		return strings.EqualFold(ga, gb)
	}
	norm := func(s string) string { return strings.TrimSuffix(strings.TrimRight(strings.TrimSpace(s), "/"), ".git") }
	return norm(a) == norm(b)
}

func repoServices(e *registry.Env, origin string) []*registry.Service {
	var out []*registry.Service
	for _, s := range e.Services {
		if s.Source != nil && sameRepo(s.Source.Repo, origin) {
			out = append(out, s)
		}
	}
	return out
}

// verifyLookup finds the dev manifest and service a checkout belongs to.
func verifyLookup(reg *registry.Registry, origin, top string, args []string) (*registry.Env, *registry.Service, error) {
	var devEnvs []*registry.Env
	for _, e := range reg.Envs {
		if e.Env == "dev" {
			devEnvs = append(devEnvs, e)
		}
	}
	projects := func(es []*registry.Env) string {
		var names []string
		for _, e := range es {
			names = append(names, e.Project)
		}
		sort.Strings(names)
		return strings.Join(names, ", ")
	}

	var env *registry.Env
	switch {
	case len(args) > 0:
		for _, e := range devEnvs {
			if strings.EqualFold(e.Project, args[0]) {
				env = e
			}
		}
		if env == nil {
			return nil, nil, fmt.Errorf("no dev manifest for project %q", args[0])
		}
	default:
		var byRepo []*registry.Env
		for _, e := range devEnvs {
			if len(repoServices(e, origin)) > 0 {
				byRepo = append(byRepo, e)
			}
		}
		matches := byRepo
		how := "origin " + origin
		if len(matches) == 0 {
			base := filepath.Base(top)
			how = "directory name " + base
			for _, e := range devEnvs {
				if e.Dev != nil && strings.TrimSpace(e.Dev.Path) != "" && filepath.Base(filepath.Clean(e.Dev.Path)) == base {
					matches = append(matches, e)
				}
			}
		}
		switch len(matches) {
		case 0:
			return nil, nil, fmt.Errorf("no dev manifest matches this checkout (origin %q, directory %q); name the project", origin, filepath.Base(top))
		case 1:
			env = matches[0]
		default:
			return nil, nil, fmt.Errorf("%s matches several projects (%s); name one", how, projects(matches))
		}
	}

	if len(args) > 1 {
		for _, s := range env.Services {
			if s.Name == args[1] {
				return env, s, nil
			}
		}
		return nil, nil, fmt.Errorf("%s/dev has no service %q", env.Project, args[1])
	}
	candidates := repoServices(env, origin)
	if len(candidates) == 0 {
		for _, s := range env.Services {
			if len(s.Secrets) > 0 || len(s.Env) > 0 {
				candidates = append(candidates, s)
			}
		}
	}
	switch len(candidates) {
	case 0:
		return env, nil, nil
	case 1:
		return env, candidates[0], nil
	}
	var names []string
	for _, s := range candidates {
		names = append(names, s.Name)
	}
	return nil, nil, fmt.Errorf("%s/dev has several services for this checkout (%s); run `houseparty verify %s <service>`",
		env.Project, strings.Join(names, ", "), env.Project)
}
