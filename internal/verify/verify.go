// Package verify runs a repository's `make verify` against its own empty
// database, free ports and the dev manifest's secrets, then tears the
// database down and optionally records the result as a GitHub commit status.
package verify

import (
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ExitSetup is the exit code when verify could not set up, tear down or write
// its status, as opposed to make itself failing.
const ExitSetup = 70

// SweepAge is how old a generated database must be before the sweep drops it.
const SweepAge = 6 * time.Hour

// MaxConcurrent bounds verify runs per machine; the worker role allows 20
// connections and each run's test pools take several.
const MaxConcurrent = 3

// DB is one database as the admin connection sees it.
type DB struct {
	Name     string
	Owner    string
	Sessions int
}

// Admin manages databases on the cluster through one role.
type Admin interface {
	// Role is the connecting role and whether it is a superuser.
	Role(ctx context.Context) (name string, superuser bool, err error)
	Create(ctx context.Context, name string) error
	Drop(ctx context.Context, name string) error
	List(ctx context.Context) ([]DB, error)
	Close()
}

// Git reads the checkout.
type Git interface {
	Head(dir string) (string, error)
	Tree(dir string) (string, error)
	// Dirty reports any change or untracked file outside .verify/.
	Dirty(dir string) (bool, error)
}

// Ports hands out free TCP ports.
type Ports interface {
	Pick() (int, error)
	// Free reports an error when port can no longer be bound.
	Free(port int) error
}

// Result is how the child process ended. Signal is set when verify stopped it
// on a signal it received.
type Result struct {
	Code   int
	Signal syscall.Signal
}

// Runner runs make in dir with exactly env, passing stdio through. On a value
// from sigs it forwards that signal to the child's process group.
type Runner interface {
	Run(dir string, argv, env []string, stdout, stderr io.Writer, sigs <-chan os.Signal) (Result, error)
}

// Status is one GitHub commit status.
type Status struct {
	State       string
	Context     string
	Description string
}

// StatusWriter writes s on commit sha of repo ("owner/name").
type StatusWriter func(ctx context.Context, repo, sha string, s Status) error

// Target names the commit a status is written on.
type Target struct {
	Repo string
	SHA  string
}

var shaRE = regexp.MustCompile(`^[0-9a-f]{40}$`)

// ParseTarget reads "owner/repo@sha" with a full 40-hex sha.
func ParseTarget(s string) (Target, error) {
	repo, sha, ok := strings.Cut(s, "@")
	owner, name, ok2 := strings.Cut(repo, "/")
	if !ok || !ok2 || owner == "" || name == "" || strings.Contains(name, "/") || !shaRE.MatchString(sha) {
		return Target{}, fmt.Errorf("--status wants <owner/repo>@<40-hex sha>, got %q", s)
	}
	return Target{Repo: repo, SHA: sha}, nil
}

// Options describe one run.
type Options struct {
	Dir     string // checkout top level
	Project string
	Full    bool
	Status  *Target
	Runner  string   // "make"
	PortVar []string // dev.ports
	// Manifest resolves the service's env and secrets maps.
	Manifest func() (map[string]string, error)
}

// Deps are the outside world.
type Deps struct {
	Out, Err io.Writer
	Now      func() time.Time
	Rand     io.Reader
	Git      Git
	Ports    Ports
	Runner   Runner
	// Connect opens the admin connection and returns the URL it used.
	Connect     func(ctx context.Context) (Admin, string, error)
	WriteStatus StatusWriter
	// Acquire takes one of the machine's run slots; nil takes none.
	Acquire func(waiting func()) (release func(), err error)
	Environ []string
	Signals <-chan os.Signal
}

// SetupError is a failure of verify itself: exit ExitSetup.
type SetupError struct{ Err error }

func (e *SetupError) Error() string { return e.Err.Error() }
func (e *SetupError) Unwrap() error { return e.Err }

func setup(format string, a ...any) (int, error) {
	return ExitSetup, &SetupError{fmt.Errorf(format, a...)}
}

// Context is the status context for a run.
func Context(full bool) string {
	if full {
		return "verify/full"
	}
	return "verify"
}

// MakeTarget is the make target for a run.
func MakeTarget(full bool) string {
	if full {
		return "verify-full"
	}
	return "verify"
}

// Run runs one verify and returns the process exit code. A non-nil error
// explains a non-zero code that make did not produce.
func Run(ctx context.Context, o Options, d Deps) (int, error) {
	if o.Status != nil {
		dirty, err := d.Git.Dirty(o.Dir)
		if err != nil {
			return setup("git status: %w", err)
		}
		if dirty {
			return setup("the checkout has uncommitted changes or untracked files; --status needs a clean tree")
		}
	}
	head, err := d.Git.Head(o.Dir)
	if err != nil {
		return setup("git HEAD: %w", err)
	}
	tree, err := d.Git.Tree(o.Dir)
	if err != nil {
		return setup("git tree: %w", err)
	}
	dirtyMark := ""
	if o.Status == nil {
		dirty, err := d.Git.Dirty(o.Dir)
		if err != nil {
			return setup("git status: %w", err)
		}
		if dirty {
			fmt.Fprintln(d.Err, "warning: the checkout has uncommitted changes; the tree below is not what was tested")
			dirtyMark = " dirty"
		}
	}

	if d.Acquire != nil {
		release, err := d.Acquire(func() {
			fmt.Fprintf(d.Err, "waiting: %d verify runs are already going on this machine\n", MaxConcurrent)
		})
		if err != nil {
			return setup("verify slot: %w", err)
		}
		defer release()
	}
	if s := pending(d.Signals); s != 0 {
		return 128 + int(s), nil
	}

	admin, adminURL, err := d.Connect(ctx)
	if err != nil {
		return setup("database admin: %w", err)
	}
	defer admin.Close()

	if dropped, err := Sweep(ctx, admin, d.Now()); err != nil {
		fmt.Fprintf(d.Err, "warning: sweep skipped: %v\n", err)
	} else if len(dropped) > 0 {
		fmt.Fprintf(d.Err, "swept %d old verify database(s): %s\n", len(dropped), strings.Join(dropped, ", "))
	}

	name, err := Name(o.Project, d.Now(), d.Rand)
	if err != nil {
		return setup("database name: %w", err)
	}
	runURL, err := WithDatabase(adminURL, name)
	if err != nil {
		return setup("%w", err)
	}
	if err := admin.Create(ctx, name); err != nil {
		return setup("create database %s: %w", name, err)
	}
	dropped := false
	drop := func() error {
		if dropped {
			return nil
		}
		dropped = true
		dctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
		defer cancel()
		if err := admin.Drop(dctx, name); err != nil {
			return fmt.Errorf("drop database %s: %w", name, err)
		}
		return nil
	}
	defer func() { _ = drop() }()

	fail := func(format string, a ...any) (int, error) {
		code, err := setup(format, a...)
		if derr := drop(); derr != nil {
			fmt.Fprintf(d.Err, "warning: %v\n", derr)
		}
		return code, err
	}

	ports, err := PickPorts(o.PortVar, d.Ports)
	if err != nil {
		return fail("%w", err)
	}
	manifest := map[string]string{}
	if o.Manifest != nil {
		if manifest, err = o.Manifest(); err != nil {
			return fail("manifest secrets: %w", err)
		}
	}
	perRun := map[string]string{"DATABASE_URL": runURL}
	for k, p := range ports {
		perRun[k] = strconv.Itoa(p)
	}
	env := ChildEnv(d.Environ, manifest, perRun)

	fmt.Fprintf(d.Out, "head %s\ntree %s%s\ndatabase %s\n", head, tree, dirtyMark, name)
	for _, k := range sortedKeys(ports) {
		fmt.Fprintf(d.Out, "%s=%d\n", k, ports[k])
	}

	for _, k := range sortedKeys(ports) {
		if err := d.Ports.Free(ports[k]); err != nil {
			return fail("port %d for %s was taken before make started: %w", ports[k], k, err)
		}
	}
	if s := pending(d.Signals); s != 0 {
		if err := drop(); err != nil {
			fmt.Fprintf(d.Err, "warning: %v\n", err)
		}
		return 128 + int(s), nil
	}

	runner := o.Runner
	if runner == "" {
		runner = "make"
	}
	res, runErr := d.Runner.Run(o.Dir, []string{runner, MakeTarget(o.Full)}, env, d.Out, d.Err, d.Signals)
	dropErr := drop()
	if runErr != nil {
		return setup("%s %s: %w", runner, MakeTarget(o.Full), runErr)
	}
	if res.Signal != 0 {
		if dropErr != nil {
			fmt.Fprintf(d.Err, "warning: %v\n", dropErr)
		}
		return 128 + int(res.Signal), nil
	}
	if dropErr != nil {
		return setup("%w", dropErr)
	}

	summary := filepath.Join(o.Dir, ".verify", "summary.md")
	if _, err := os.Stat(summary); err == nil {
		fmt.Fprintln(d.Out, summary)
	} else if res.Code == 0 {
		return setup("%s %s exited 0 but wrote no %s", runner, MakeTarget(o.Full), summary)
	}

	if o.Status != nil {
		st := Status{State: "failure", Context: Context(o.Full), Description: "tree=" + tree}
		if res.Code == 0 {
			st.State = "success"
		}
		if err := d.WriteStatus(ctx, o.Status.Repo, o.Status.SHA, st); err != nil {
			return setup("write status: %w", err)
		}
		fmt.Fprintf(d.Out, "status %s=%s on %s@%s\n", st.Context, st.State, o.Status.Repo, o.Status.SHA)
	}
	return res.Code, nil
}

func pending(sigs <-chan os.Signal) syscall.Signal {
	if sigs == nil {
		return 0
	}
	select {
	case s := <-sigs:
		if ss, ok := s.(syscall.Signal); ok {
			return ss
		}
		return syscall.SIGTERM
	default:
		return 0
	}
}

func sortedKeys[V any](m map[string]V) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

const nameAlphabet = "abcdefghijklmnopqrstuvwxyz0123456789"

var (
	nameRE    = regexp.MustCompile(`^v_[a-z0-9_]+_(\d{8}T\d{6})_[a-z0-9]{6}$`)
	envNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)
)

const nameTime = "20060102T150405"

// Name returns v_<project>_<yyyymmddThhmmss UTC>_<6 random [a-z0-9]>, with the
// project lowercased, every other character turned into _, and cut so the
// whole name fits Postgres's 63 bytes.
func Name(project string, now time.Time, rnd io.Reader) (string, error) {
	if rnd == nil {
		rnd = rand.Reader
	}
	var b strings.Builder
	for _, r := range strings.ToLower(project) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '_' {
			b.WriteRune(r)
		} else {
			b.WriteByte('_')
		}
	}
	p := b.String()
	if p == "" {
		p = "x"
	}
	buf := make([]byte, 6)
	if _, err := io.ReadFull(rnd, buf); err != nil {
		return "", err
	}
	for i, c := range buf {
		buf[i] = nameAlphabet[int(c)%len(nameAlphabet)]
	}
	suffix := "_" + now.UTC().Format(nameTime) + "_" + string(buf)
	if max := 63 - len("v_") - len(suffix); len(p) > max {
		p = p[:max]
	}
	return "v_" + p + suffix, nil
}

// Generated reports whether name is one Name produced, and when.
func Generated(name string) (time.Time, bool) {
	m := nameRE.FindStringSubmatch(name)
	if m == nil {
		return time.Time{}, false
	}
	t, err := time.ParseInLocation(nameTime, m[1], time.UTC)
	if err != nil {
		return time.Time{}, false
	}
	return t, true
}

// Sweepable reports whether the sweep may drop db when connected as role.
func Sweepable(db DB, role string, now time.Time) bool {
	if db.Owner != role || db.Sessions > 0 {
		return false
	}
	t, ok := Generated(db.Name)
	return ok && now.Sub(t) > SweepAge
}

// ErrSuperuser is returned when the sweep is asked to run as a superuser,
// which owns or can drop everything on the cluster.
var ErrSuperuser = errors.New("connected as a superuser; the sweep only runs as the worker's own role")

// Sweep drops this role's generated databases older than SweepAge with no
// live session, and returns their names.
func Sweep(ctx context.Context, admin Admin, now time.Time) ([]string, error) {
	role, super, err := admin.Role(ctx)
	if err != nil {
		return nil, err
	}
	if super {
		return nil, ErrSuperuser
	}
	dbs, err := admin.List(ctx)
	if err != nil {
		return nil, err
	}
	var dropped []string
	for _, db := range dbs {
		if !Sweepable(db, role, now) {
			continue
		}
		if err := admin.Drop(ctx, db.Name); err != nil {
			return dropped, fmt.Errorf("drop %s: %w", db.Name, err)
		}
		dropped = append(dropped, db.Name)
	}
	return dropped, nil
}

// WithDatabase returns the admin URL pointing at database name instead.
func WithDatabase(adminURL, name string) (string, error) {
	u, err := url.Parse(adminURL)
	if err != nil || (u.Scheme != "postgres" && u.Scheme != "postgresql") || u.Host == "" {
		return "", errors.New("the admin database_url is not a postgres:// URL")
	}
	u.Path = "/" + name
	u.RawPath = ""
	return u.String(), nil
}

// PickPorts returns a distinct free port for PORT and each named variable.
func PickPorts(vars []string, p Ports) (map[string]int, error) {
	names := append([]string{"PORT"}, vars...)
	out := map[string]int{}
	used := map[int]bool{}
	for _, n := range names {
		if !envNameRE.MatchString(n) {
			return nil, fmt.Errorf("dev.ports: %q is not an env var name", n)
		}
		if _, ok := out[n]; ok {
			continue
		}
		for tries := 0; ; tries++ {
			port, err := p.Pick()
			if err != nil {
				return nil, fmt.Errorf("pick a port for %s: %w", n, err)
			}
			if !used[port] {
				used[port] = true
				out[n] = port
				break
			}
			if tries > 20 {
				return nil, fmt.Errorf("pick a port for %s: no distinct free port", n)
			}
		}
	}
	return out, nil
}

// ChildEnv layers the inherited environment, then the manifest's values, then
// the per-run values, so a manifest DATABASE_URL or PORT never reaches a run.
func ChildEnv(inherited []string, manifest, perRun map[string]string) []string {
	merged := map[string]string{}
	var order []string
	set := func(k, v string) {
		if _, ok := merged[k]; !ok {
			order = append(order, k)
		}
		merged[k] = v
	}
	for _, kv := range inherited {
		if k, v, ok := strings.Cut(kv, "="); ok {
			set(k, v)
		}
	}
	for _, k := range sortedKeys(manifest) {
		set(k, manifest[k])
	}
	for _, k := range sortedKeys(perRun) {
		set(k, perRun[k])
	}
	out := make([]string, 0, len(order))
	for _, k := range order {
		out = append(out, k+"="+merged[k])
	}
	return out
}
