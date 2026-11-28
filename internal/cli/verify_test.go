package cli

import (
	"bytes"
	"context"
	"errors"
	"io"
	"os"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/verify"
)

func verifyRegistry() *registry.Registry {
	return &registry.Registry{Envs: []*registry.Env{
		{Project: "widgets", Env: "dev", Dev: &registry.Dev{Path: "~/code/example-org/widgets"}, Services: []*registry.Service{
			{Name: "web", Source: &registry.Source{Repo: "https://github.com/example-org/widgets"}, Secrets: map[string]string{"OPENAI_API_KEY": "env://X"}},
			{Name: "db"},
		}},
		{Project: "widgets", Env: "prod", Services: []*registry.Service{
			{Name: "web", Source: &registry.Source{Repo: "https://github.com/example-org/widgets"}},
		}},
		{Project: "globex", Env: "dev", Dev: &registry.Dev{Path: "../globex"}, Services: []*registry.Service{
			{Name: "api", Env: map[string]string{"A": "1"}},
			{Name: "worker", Env: map[string]string{"B": "2"}},
		}},
		{Project: "mono", Env: "dev", Services: []*registry.Service{
			{Name: "a", Source: &registry.Source{Repo: "git@github.com:me/mono.git"}},
			{Name: "b", Source: &registry.Source{Repo: "git@github.com:me/mono.git"}},
		}},
	}}
}

func TestVerifyLookupByRemote(t *testing.T) {
	env, svc, err := verifyLookup(verifyRegistry(), "git@github.com:Example-Org/widgets.git", "/w/task-17", nil)
	if err != nil {
		t.Fatal(err)
	}
	if env.Project != "widgets" || env.Env != "dev" || svc.Name != "web" {
		t.Fatalf("got %s/%s %s", env.Project, env.Env, svc.Name)
	}
}

func TestVerifyLookupByDevPathBasename(t *testing.T) {
	env, svc, err := verifyLookup(verifyRegistry(), "https://github.com/me/other", "/w/worktrees/globex", []string{})
	if err == nil {
		t.Fatalf("globex has two candidate services, got %v %v", env, svc)
	}
	if !strings.Contains(err.Error(), "houseparty verify globex <service>") {
		t.Fatalf("err = %v", err)
	}
	env, svc, err = verifyLookup(verifyRegistry(), "", "/w/worktrees/globex", []string{"globex", "api"})
	if err != nil || env.Project != "globex" || svc.Name != "api" {
		t.Fatalf("%v %v %v", env, svc, err)
	}
}

func TestVerifyLookupAmbiguousService(t *testing.T) {
	_, _, err := verifyLookup(verifyRegistry(), "https://github.com/me/mono", "/w/mono", nil)
	if err == nil || !strings.Contains(err.Error(), "a, b") {
		t.Fatalf("err = %v", err)
	}
}

func TestVerifyLookupAmbiguousProject(t *testing.T) {
	reg := verifyRegistry()
	reg.Envs = append(reg.Envs, &registry.Env{Project: "widgets-2", Env: "dev", Services: []*registry.Service{
		{Name: "web", Source: &registry.Source{Repo: "https://github.com/example-org/widgets.git"}},
	}})
	_, _, err := verifyLookup(reg, "https://github.com/example-org/widgets", "/w/x", nil)
	if err == nil || !strings.Contains(err.Error(), "several projects") {
		t.Fatalf("err = %v", err)
	}
}

func TestVerifyLookupNoMatchAndDevOnly(t *testing.T) {
	if _, _, err := verifyLookup(verifyRegistry(), "https://github.com/me/nothing", "/w/nothing", nil); err == nil {
		t.Fatal("matched nothing but returned no error")
	}
	if _, _, err := verifyLookup(verifyRegistry(), "", "/w/x", []string{"absent"}); err == nil {
		t.Fatal("unknown project accepted")
	}
}

func TestParseVerifyArgs(t *testing.T) {
	sha := strings.Repeat("e", 40)
	a, err := parseVerifyArgs([]string{"--full", "--status", "o/r@" + sha, "proj", "svc"})
	if err != nil || !a.full || a.status.SHA != sha || len(a.positional) != 2 {
		t.Fatalf("%+v %v", a, err)
	}
	for _, bad := range [][]string{{"--sweep", "proj"}, {"--status"}, {"--status", "o/r@abc"}, {"a", "b", "c"}, {"--nope"}} {
		if _, err := parseVerifyArgs(bad); err == nil {
			t.Errorf("accepted %v", bad)
		}
	}
}

type cliFakeGit struct {
	top, origin string
	dirty       bool
}

func (g cliFakeGit) Head(string) (string, error)     { return strings.Repeat("a", 40), nil }
func (g cliFakeGit) Tree(string) (string, error)     { return strings.Repeat("b", 40), nil }
func (g cliFakeGit) Dirty(string) (bool, error)      { return g.dirty, nil }
func (g cliFakeGit) TopLevel(string) (string, error) { return g.top, nil }
func (g cliFakeGit) Origin(string) (string, error)   { return g.origin, nil }

type cliFakeRunner struct{ code int }

func (r cliFakeRunner) Run(dir string, _, _ []string, _, _ io.Writer, _ <-chan os.Signal) (verify.Result, error) {
	_ = os.MkdirAll(dir+"/.verify", 0o755)
	_ = os.WriteFile(dir+"/.verify/summary.md", nil, 0o644)
	return verify.Result{Code: r.code}, nil
}

type cliFakeAdmin struct{ dropped int }

func (a *cliFakeAdmin) Role(context.Context) (string, bool, error) {
	return "fixture_worker", false, nil
}
func (a *cliFakeAdmin) Create(context.Context, string) error      { return nil }
func (a *cliFakeAdmin) Drop(context.Context, string) error        { a.dropped++; return nil }
func (a *cliFakeAdmin) List(context.Context) ([]verify.DB, error) { return nil, nil }
func (a *cliFakeAdmin) Close()                                    {}

type mapResolver map[string]string

func (m mapResolver) CanResolve(p string) bool { _, ok := m[p]; return ok }
func (m mapResolver) Resolve(p string) (string, error) {
	if v, ok := m[p]; ok {
		return v, nil
	}
	return "", errors.New("denied")
}

func withVerifyFakes(t *testing.T, git cliFakeGit, runner verify.Runner, admin *cliFakeAdmin) {
	t.Helper()
	isolatedHome(t)
	oldGit, oldRunner, oldConnect, oldMachine, oldStatus := verifyGit, verifyRunner, verifyConnect, verifyMachine, verifyStatus
	t.Cleanup(func() {
		verifyGit, verifyRunner, verifyConnect, verifyMachine, verifyStatus = oldGit, oldRunner, oldConnect, oldMachine, oldStatus
	})
	verifyGit, verifyRunner = git, runner
	verifyMachine = func() string { return "fixture-worker-1-dev-machine" }
	verifyConnect = func(context.Context, string) (verify.Admin, error) { return admin, nil }
	verifyStatus = func(context.Context, string, string, verify.Status) error { return nil }
}

func verifyContext() *Context {
	ctx := &Context{Cfg: config.Defaults(), Out: &bytes.Buffer{}, Err: &bytes.Buffer{}, reg: verifyRegistry()}
	ctx.Resolver = mapResolver{
		"vault://secret/fleet/postgres/fixture-worker-1-dev-machine#database_url": "postgres://fixture_worker:pw@db:5432/fixture_worker",
		"env://X": "secret-value",
	}
	return ctx
}

func TestRunVerifyPassesMakeExitCode(t *testing.T) {
	admin := &cliFakeAdmin{}
	withVerifyFakes(t, cliFakeGit{top: t.TempDir(), origin: "https://github.com/example-org/widgets"}, cliFakeRunner{code: 4}, admin)
	err := runVerify(verifyContext(), nil)
	if exitCode(err) != 4 {
		t.Fatalf("exit %d (%v), want 4", exitCode(err), err)
	}
	if admin.dropped != 1 {
		t.Fatalf("dropped %d databases", admin.dropped)
	}
}

func TestRunVerifySetupFailureIs70(t *testing.T) {
	withVerifyFakes(t, cliFakeGit{top: t.TempDir(), origin: "https://github.com/me/unknown"}, cliFakeRunner{}, &cliFakeAdmin{})
	if err := runVerify(verifyContext(), nil); exitCode(err) != verify.ExitSetup {
		t.Fatalf("exit %d (%v), want 70", exitCode(err), err)
	}
}

func TestRunVerifyDirtyStatusIs70(t *testing.T) {
	withVerifyFakes(t, cliFakeGit{top: t.TempDir(), origin: "https://github.com/example-org/widgets", dirty: true}, cliFakeRunner{}, &cliFakeAdmin{})
	err := runVerify(verifyContext(), []string{"--status", "o/r@" + strings.Repeat("1", 40)})
	if exitCode(err) != verify.ExitSetup || !strings.Contains(err.Error(), "clean tree") {
		t.Fatalf("exit %d (%v), want 70", exitCode(err), err)
	}
}

func TestRunVerifySuccess(t *testing.T) {
	withVerifyFakes(t, cliFakeGit{top: t.TempDir(), origin: "https://github.com/example-org/widgets"}, cliFakeRunner{}, &cliFakeAdmin{})
	ctx := verifyContext()
	if err := runVerify(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(ctx.Out.(*bytes.Buffer).String(), "secret-value") {
		t.Fatal("a secret value reached the output")
	}
}
