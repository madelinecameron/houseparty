package verify

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"syscall"
	"testing"
	"time"
)

var now = time.Date(2026, 11, 28, 20, 0, 0, 0, time.UTC)

type fakeAdmin struct {
	role    string
	super   bool
	dbs     []DB
	created []string
	dropped []string
	dropErr error
	closed  bool
}

func (a *fakeAdmin) Role(context.Context) (string, bool, error) { return a.role, a.super, nil }
func (a *fakeAdmin) Create(_ context.Context, n string) error {
	a.created = append(a.created, n)
	return nil
}
func (a *fakeAdmin) Drop(_ context.Context, n string) error {
	a.dropped = append(a.dropped, n)
	return a.dropErr
}
func (a *fakeAdmin) List(context.Context) ([]DB, error) { return a.dbs, nil }
func (a *fakeAdmin) Close()                             { a.closed = true }

type fakeGit struct {
	dirty bool
}

func (fakeGit) Head(string) (string, error)  { return strings.Repeat("a", 40), nil }
func (fakeGit) Tree(string) (string, error)  { return strings.Repeat("b", 40), nil }
func (g fakeGit) Dirty(string) (bool, error) { return g.dirty, nil }

type fakePorts struct{ next int }

func (p *fakePorts) Pick() (int, error) { p.next++; return 40000 + p.next, nil }
func (*fakePorts) Free(int) error       { return nil }

type fakeRunner struct {
	res    Result
	err    error
	called bool
	argv   []string
	env    []string
	write  bool // write .verify/summary.md
}

func (r *fakeRunner) Run(dir string, argv, env []string, _, _ io.Writer, _ <-chan os.Signal) (Result, error) {
	r.called, r.argv, r.env = true, argv, env
	if r.write {
		_ = os.MkdirAll(filepath.Join(dir, ".verify"), 0o755)
		_ = os.WriteFile(filepath.Join(dir, ".verify", "summary.md"), []byte("ok\n"), 0o644)
	}
	return r.res, r.err
}

type harness struct {
	opts     Options
	deps     Deps
	admin    *fakeAdmin
	runner   *fakeRunner
	statuses []Status
	out      *bytes.Buffer
}

func newHarness(t *testing.T) *harness {
	h := &harness{
		admin:  &fakeAdmin{role: "fixture_worker"},
		runner: &fakeRunner{write: true},
		out:    &bytes.Buffer{},
	}
	h.opts = Options{Dir: t.TempDir(), Project: "widgets", Runner: "make"}
	h.deps = Deps{
		Out:    h.out,
		Err:    &bytes.Buffer{},
		Now:    func() time.Time { return now },
		Rand:   strings.NewReader("abcdefghijkl"),
		Git:    fakeGit{},
		Ports:  &fakePorts{},
		Runner: h.runner,
		Connect: func(context.Context) (Admin, string, error) {
			return h.admin, "postgres://fixture_worker:pw@db.example:5432/fixture_worker?sslmode=disable", nil
		},
		WriteStatus: func(_ context.Context, repo, sha string, s Status) error {
			h.statuses = append(h.statuses, s)
			return nil
		},
		Environ: []string{"HOME=/home/w", "PORT=1", "DATABASE_URL=postgres://shared"},
	}
	return h
}

func (h *harness) run() (int, error) { return Run(context.Background(), h.opts, h.deps) }

func target() *Target { return &Target{Repo: "o/r", SHA: strings.Repeat("c", 40)} }

func envMap(env []string) map[string]string {
	m := map[string]string{}
	for _, kv := range env {
		k, v, _ := strings.Cut(kv, "=")
		m[k] = v
	}
	return m
}

func TestNameShapeAndCut(t *testing.T) {
	n, err := Name("Widgets", now, strings.NewReader("\x00\x01\x02\x03\x04\x05"))
	if err != nil {
		t.Fatal(err)
	}
	if n != "v_widgets_20261128T200000_abcdef" {
		t.Fatalf("name = %q", n)
	}
	if _, ok := Generated(n); !ok {
		t.Fatalf("Generated(%q) = false", n)
	}
	long, _ := Name(strings.Repeat("p", 100), now, strings.NewReader("zzzzzz"))
	if len(long) != 63 {
		t.Fatalf("long name is %d bytes: %q", len(long), long)
	}
	if _, ok := Generated(long); !ok {
		t.Fatalf("cut name %q does not match the pattern", long)
	}
}

func TestSweepable(t *testing.T) {
	old := "v_app_20261128T100000_abc123"
	young := "v_app_20261128T190000_abc123"
	cases := []struct {
		db   DB
		want bool
	}{
		{DB{Name: old, Owner: "fixture_worker"}, true},
		{DB{Name: old, Owner: "someone"}, false},
		{DB{Name: young, Owner: "fixture_worker"}, false},
		{DB{Name: old, Owner: "fixture_worker", Sessions: 1}, false},
		{DB{Name: "v_app_20261128T100000_ABC123", Owner: "fixture_worker"}, false},
		{DB{Name: "acme_dev", Owner: "fixture_worker"}, false},
		{DB{Name: old + "x", Owner: "fixture_worker"}, false},
	}
	for _, c := range cases {
		if got := Sweepable(c.db, "fixture_worker", now); got != c.want {
			t.Errorf("Sweepable(%+v) = %v, want %v", c.db, got, c.want)
		}
	}
}

func TestSweepDropsOnlySelected(t *testing.T) {
	a := &fakeAdmin{role: "fixture_worker", dbs: []DB{
		{Name: "v_app_20261128T100000_abc123", Owner: "fixture_worker"},
		{Name: "v_app_20261128T100000_def456", Owner: "fixture_worker", Sessions: 2},
		{Name: "example-ops", Owner: "fixture_worker"},
	}}
	dropped, err := Sweep(context.Background(), a, now)
	if err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(dropped, []string{"v_app_20261128T100000_abc123"}) || !slices.Equal(a.dropped, dropped) {
		t.Fatalf("dropped %v (admin saw %v)", dropped, a.dropped)
	}
}

func TestSweepRefusesSuperuser(t *testing.T) {
	a := &fakeAdmin{role: "postgres", super: true, dbs: []DB{{Name: "v_app_20261128T100000_abc123", Owner: "postgres"}}}
	if _, err := Sweep(context.Background(), a, now); !errors.Is(err, ErrSuperuser) {
		t.Fatalf("err = %v, want ErrSuperuser", err)
	}
	if len(a.dropped) != 0 {
		t.Fatalf("dropped %v as superuser", a.dropped)
	}
}

func TestPerRunValuesWin(t *testing.T) {
	h := newHarness(t)
	h.opts.PortVar = []string{"WS_PORT"}
	h.opts.Manifest = func() (map[string]string, error) {
		return map[string]string{"DATABASE_URL": "postgres://dev-shared", "PORT": "3000", "WS_PORT": "3001", "API_KEY": "k"}, nil
	}
	code, err := h.run()
	if code != 0 || err != nil {
		t.Fatalf("code %d err %v", code, err)
	}
	env := envMap(h.runner.env)
	name := h.admin.created[0]
	if env["DATABASE_URL"] != "postgres://fixture_worker:pw@db.example:5432/"+name+"?sslmode=disable" {
		t.Errorf("DATABASE_URL = %q", env["DATABASE_URL"])
	}
	if env["PORT"] == "3000" || env["PORT"] == "1" || env["WS_PORT"] == "3001" || env["PORT"] == env["WS_PORT"] {
		t.Errorf("ports not per-run: PORT=%s WS_PORT=%s", env["PORT"], env["WS_PORT"])
	}
	if env["API_KEY"] != "k" || env["HOME"] != "/home/w" {
		t.Errorf("manifest or inherited value lost: %v", env)
	}
	if !slices.Equal(h.runner.argv, []string{"make", "verify"}) {
		t.Errorf("argv = %v", h.runner.argv)
	}
}

func TestExitCodeIsMakes(t *testing.T) {
	h := newHarness(t)
	h.runner.res = Result{Code: 2}
	code, err := h.run()
	if code != 2 || err != nil {
		t.Fatalf("code %d err %v, want 2 nil", code, err)
	}
	if !slices.Equal(h.admin.dropped, h.admin.created) {
		t.Fatalf("created %v dropped %v", h.admin.created, h.admin.dropped)
	}
}

func TestStatusFields(t *testing.T) {
	for _, full := range []bool{false, true} {
		for _, makeCode := range []int{0, 1} {
			h := newHarness(t)
			h.opts.Full = full
			h.opts.Status = target()
			h.runner.res = Result{Code: makeCode}
			code, _ := h.run()
			if code != makeCode {
				t.Fatalf("code %d, want %d", code, makeCode)
			}
			want := Status{State: "success", Context: "verify", Description: "tree=" + strings.Repeat("b", 40)}
			if full {
				want.Context = "verify/full"
				if h.runner.argv[1] != "verify-full" {
					t.Errorf("--full ran %v", h.runner.argv)
				}
			}
			if makeCode != 0 {
				want.State = "failure"
			}
			if len(h.statuses) != 1 || h.statuses[0] != want {
				t.Errorf("full=%v code=%d: statuses %+v, want %+v", full, makeCode, h.statuses, want)
			}
		}
	}
}

func TestDirtyTreeRefusedWithStatus(t *testing.T) {
	h := newHarness(t)
	h.deps.Git = fakeGit{dirty: true}
	h.opts.Status = target()
	connected := false
	h.deps.Connect = func(context.Context) (Admin, string, error) { connected = true; return h.admin, "", nil }
	code, err := h.run()
	if code != ExitSetup || err == nil {
		t.Fatalf("code %d err %v, want 70", code, err)
	}
	if connected || h.runner.called || len(h.statuses) > 0 {
		t.Fatal("work done after a dirty tree was refused")
	}
}

func TestDirtyTreeWarnsWithoutStatus(t *testing.T) {
	h := newHarness(t)
	h.deps.Git = fakeGit{dirty: true}
	if code, _ := h.run(); code != 0 {
		t.Fatalf("code %d", code)
	}
	if !strings.Contains(h.out.String(), "dirty") {
		t.Fatalf("output does not mark the tree dirty:\n%s", h.out)
	}
}

func TestSetupFailuresWriteNoStatus(t *testing.T) {
	cases := map[string]func(h *harness){
		"missing summary": func(h *harness) { h.runner.write = false },
		"make not started": func(h *harness) {
			h.runner.err = errors.New("exec: make: not found")
		},
		"manifest secret denied": func(h *harness) {
			h.opts.Manifest = func() (map[string]string, error) { return nil, errors.New("permission denied") }
		},
		"connect failed": func(h *harness) {
			h.deps.Connect = func(context.Context) (Admin, string, error) { return nil, "", errors.New("vault denied") }
		},
		"drop failed": func(h *harness) { h.admin.dropErr = errors.New("boom") },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			h := newHarness(t)
			h.opts.Status = target()
			mutate(h)
			code, err := h.run()
			if code != ExitSetup || err == nil {
				t.Fatalf("code %d err %v, want 70", code, err)
			}
			if len(h.statuses) != 0 {
				t.Fatalf("status written on a setup failure: %+v", h.statuses)
			}
			if len(h.admin.created) > 0 && len(h.admin.dropped) == 0 {
				t.Fatal("database not dropped")
			}
		})
	}
}

func TestStatusWriteFailureIs70(t *testing.T) {
	h := newHarness(t)
	h.opts.Status = target()
	h.deps.WriteStatus = func(context.Context, string, string, Status) error { return errors.New("403") }
	if code, err := h.run(); code != ExitSetup || err == nil {
		t.Fatalf("code %d err %v", code, err)
	}
}

func TestMissingSummaryAfterFailureKeepsMakeCode(t *testing.T) {
	h := newHarness(t)
	h.runner.write = false
	h.runner.res = Result{Code: 2}
	if code, err := h.run(); code != 2 || err != nil {
		t.Fatalf("code %d err %v", code, err)
	}
}

func TestSignalTearsDownAndExits128PlusN(t *testing.T) {
	h := newHarness(t)
	h.opts.Status = target()
	h.runner.res = Result{Signal: syscall.SIGINT}
	code, err := h.run()
	if code != 130 || err != nil {
		t.Fatalf("code %d err %v, want 130", code, err)
	}
	if len(h.admin.dropped) != 1 || h.admin.dropped[0] != h.admin.created[0] {
		t.Fatalf("created %v dropped %v", h.admin.created, h.admin.dropped)
	}
	if len(h.statuses) != 0 {
		t.Fatal("status written for a stopped run")
	}
}

func TestSignalBeforeMakeSkipsMake(t *testing.T) {
	h := newHarness(t)
	sigs := make(chan os.Signal, 1)
	sigs <- syscall.SIGTERM
	h.deps.Signals = sigs
	code, _ := h.run()
	if code != 128+int(syscall.SIGTERM) {
		t.Fatalf("code %d", code)
	}
	if h.runner.called {
		t.Fatal("make ran after a signal")
	}
}

func TestSweepRunsFirstAndSuperuserOnlyWarns(t *testing.T) {
	h := newHarness(t)
	h.admin.dbs = []DB{{Name: "v_old_20261128T100000_abc123", Owner: "fixture_worker"}}
	if code, _ := h.run(); code != 0 {
		t.Fatalf("code %d", code)
	}
	if h.admin.dropped[0] != "v_old_20261128T100000_abc123" {
		t.Fatalf("dropped %v", h.admin.dropped)
	}

	h = newHarness(t)
	h.admin.super = true
	if code, _ := h.run(); code != 0 {
		t.Fatalf("superuser run code %d", code)
	}
	if !strings.Contains(h.deps.Err.(*bytes.Buffer).String(), "sweep skipped") {
		t.Fatal("no warning that the sweep was skipped")
	}
}

func TestParseTarget(t *testing.T) {
	sha := strings.Repeat("0", 40)
	if tg, err := ParseTarget("o/r@" + sha); err != nil || tg.Repo != "o/r" || tg.SHA != sha {
		t.Fatalf("%+v %v", tg, err)
	}
	for _, bad := range []string{"o/r", "o@" + sha, "o/r@abc", "o/r/x@" + sha} {
		if _, err := ParseTarget(bad); err == nil {
			t.Errorf("ParseTarget(%q) accepted", bad)
		}
	}
}

func TestDirtyPorcelain(t *testing.T) {
	if DirtyPorcelain("?? .verify/\n M .verify/summary.md\n") {
		t.Error(".verify/ counted as dirty")
	}
	if !DirtyPorcelain("?? .verify/\n?? new.go\n") {
		t.Error("untracked file not dirty")
	}
	if !DirtyPorcelain(" M main.go\n") {
		t.Error("change not dirty")
	}
}

func TestWithDatabase(t *testing.T) {
	got, err := WithDatabase("postgresql://u:p@h:5432/fixture_worker?sslmode=require", "v_x")
	if err != nil || got != "postgresql://u:p@h:5432/v_x?sslmode=require" {
		t.Fatalf("%q %v", got, err)
	}
	if _, err := WithDatabase("host=h user=u", "v_x"); err == nil {
		t.Fatal("accepted a keyword DSN")
	}
}

func TestPickPortsRejectsBadName(t *testing.T) {
	if _, err := PickPorts([]string{"WS PORT"}, &fakePorts{}); err == nil {
		t.Fatal("accepted a bad env var name")
	}
}
