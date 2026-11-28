package cli

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/leadtime"
	"github.com/madelinecameron/houseparty/internal/metrics"
	"github.com/madelinecameron/houseparty/internal/secrets"
)

// localSSH puts an ssh on PATH that runs the remote command on this machine,
// so a files deploy, its health check and its rollback all really happen,
// into a temp dir.
func localSSH(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nfor a; do last=$a; done\nexec sh -c \"$last\"\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", t.TempDir())
}

func gitT(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", append([]string{"-C", dir}, args...)...)
	c.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

type rollbackFixture struct {
	ctx     *Context
	out     *bytes.Buffer
	repo    string
	dest    string
	home    string
	pushed  []history.Record
	commits []string
}

func newRollbackFixture(t *testing.T) *rollbackFixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	f := &rollbackFixture{home: isolatedHome(t)}
	localSSH(t)
	t.Setenv("TMPDIR", t.TempDir())
	root := t.TempDir()
	f.repo, f.dest = filepath.Join(root, "repo"), filepath.Join(root, "dest")
	clone := filepath.Join(root, "clone")
	gitT(t, root, "init", "-q", "-b", "main", f.repo)
	f.commit(t, "good")
	gitT(t, root, "clone", "-q", f.repo, clone)

	manifest := `project: proj
env: prod
services:
  - name: job
    role: cron
    connect: ssh
    host: box
    user: me
    source:
      repo: ` + f.repo + `
      branch: main
      revision_from: file
    health:
      cmd: grep -q good ` + f.dest + `/state.txt
    deploy:
      method: files
      checkout: ` + clone + `
      path: ` + f.dest + `
      after: cat state.txt > after.log
      rollback: true
`
	reg := t.TempDir()
	if err := os.WriteFile(filepath.Join(reg, "prod.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	f.out = &bytes.Buffer{}
	f.ctx = &Context{
		Cfg: &config.Config{RegistryPath: reg}, Out: f.out, Err: f.out, Resolver: secrets.Default(),
		HealthWithin: 200 * time.Millisecond, HealthEvery: 20 * time.Millisecond,
		PushMetrics: func(r history.Record, _ *leadtime.Report) error { f.pushed = append(f.pushed, r); return nil },
	}
	return f
}

func (f *rollbackFixture) commit(t *testing.T, state string) {
	t.Helper()
	if err := os.WriteFile(filepath.Join(f.repo, "state.txt"), []byte(state+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitT(t, f.repo, "add", ".")
	gitT(t, f.repo, "commit", "-q", "-m", state)
	f.commits = append(f.commits, gitT(t, f.repo, "rev-parse", "HEAD"))
}

func (f *rollbackFixture) read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.dest, name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

func TestUnhealthyFilesDeployRollsBack(t *testing.T) {
	f := newRollbackFixture(t)
	if err := runDeploy(f.ctx, []string{"proj", "prod", "job"}); err != nil {
		t.Fatalf("first deploy: %v\n%s", err, f.out)
	}
	good := f.commits[0]
	f.commit(t, "bad")

	err := runDeploy(f.ctx, []string{"proj", "prod", "job"})
	if err == nil || !strings.Contains(err.Error(), "health check failed") || !strings.Contains(err.Error(), "rolled back to "+good[:19]) {
		t.Fatalf("err = %v\n%s", err, f.out)
	}
	if got := f.read(t, "REVISION"); got != good {
		t.Errorf("REVISION = %s, want the rolled back %s", got, good)
	}
	if got := f.read(t, "after.log"); got != "good" {
		t.Errorf("after ran on %q; the rollback must run it again", got)
	}

	recs, _, _ := history.Read(history.Path(f.home))
	if len(recs) != 2 || !recs[0].OK || recs[0].Outcome() != "ok" {
		t.Fatalf("records = %+v", recs)
	}
	r := recs[1]
	if r.OK || !r.RolledBack || r.RolledBackTo != good || r.Outcome() != "rolled_back" {
		t.Errorf("record = %+v", r)
	}
	if len(f.pushed) != 2 || !strings.Contains(metrics.Lines(f.pushed[1]), `outcome="rolled_back"`) {
		t.Errorf("metrics = %+v", f.pushed)
	}
}

func TestUnhealthyFirstDeployHasNothingToRollBackTo(t *testing.T) {
	f := newRollbackFixture(t)
	f.commit(t, "bad")
	err := runDeploy(f.ctx, []string{"proj", "prod", "job"})
	if err == nil || !strings.Contains(err.Error(), "nothing to roll back to") {
		t.Fatalf("err = %v\n%s", err, f.out)
	}
	recs, _, _ := history.Read(history.Path(f.home))
	if len(recs) != 1 || recs[0].Outcome() != "failed" || recs[0].RolledBackTo != "" {
		t.Errorf("records = %+v", recs)
	}
}

func TestDryRunSaysItWillCheckHealth(t *testing.T) {
	f := newRollbackFixture(t)
	f.ctx.DryRun = true
	if err := runDeploy(f.ctx, []string{"proj", "prod", "job"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "rolls back to what runs now") {
		t.Errorf("dry run:\n%s", f.out)
	}
	if _, err := os.Stat(f.dest); !os.IsNotExist(err) {
		t.Errorf("a dry run must not touch the box: %v", err)
	}
}

func (f *rollbackFixture) retiring(t *testing.T) (old string) {
	t.Helper()
	old = filepath.Join(t.TempDir(), "old.env")
	if err := os.WriteFile(old, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.setAfter(t, "cat state.txt > after.log\n      retire:\n        - "+old)
	return old
}

func TestDeployDeletesRetiredPathsOnceHealthy(t *testing.T) {
	f := newRollbackFixture(t)
	old := f.retiring(t)

	f.ctx.DryRun = true
	if err := runDeploy(f.ctx, []string{"proj", "prod", "job"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(f.out.String(), "then deletes on box: "+old) {
		t.Errorf("dry run should list the retired paths:\n%s", f.out)
	}
	if _, err := os.Stat(old); err != nil {
		t.Fatalf("a dry run must not delete: %v", err)
	}

	f.ctx.DryRun = false
	if err := runDeploy(f.ctx, []string{"proj", "prod", "job"}); err != nil {
		t.Fatalf("%v\n%s", err, f.out)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("the retired path must be gone after a healthy deploy: %v", err)
	}
	if err := runDeploy(f.ctx, []string{"proj", "prod", "job"}); err != nil {
		t.Fatalf("a path that is already gone must not fail the next deploy: %v\n%s", err, f.out)
	}
}

func TestRolledBackDeployKeepsRetiredPaths(t *testing.T) {
	f := newRollbackFixture(t)
	if err := runDeploy(f.ctx, []string{"proj", "prod", "job"}); err != nil {
		t.Fatalf("first deploy: %v\n%s", err, f.out)
	}
	old := f.retiring(t)
	f.commit(t, "bad")
	if err := runDeploy(f.ctx, []string{"proj", "prod", "job"}); err == nil || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("err = %v\n%s", err, f.out)
	}
	if _, err := os.Stat(old); err != nil {
		t.Errorf("a rolled-back deploy must keep what the old revision reads: %v", err)
	}
}

// A deploy whose own command fails after changing the box (here `after`
// refuses the bad state, as a failed one-shot gate stops compose up) still
// checks health and rolls back.
func TestFailedDeployCommandStillRollsBackWhenUnhealthy(t *testing.T) {
	f := newRollbackFixture(t)
	if err := runDeploy(f.ctx, []string{"proj", "prod", "job"}); err != nil {
		t.Fatalf("first deploy: %v\n%s", err, f.out)
	}
	good := f.commits[0]
	f.setAfter(t, "grep -q good state.txt")
	f.commit(t, "bad")
	err := runDeploy(f.ctx, []string{"proj", "prod", "job"})
	if err == nil || !strings.Contains(err.Error(), "and the health check failed after it") || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("err = %v\n%s", err, f.out)
	}
	if got := f.read(t, "REVISION"); got != good {
		t.Errorf("REVISION = %s, want %s", got, good)
	}
	recs, _, _ := history.Read(history.Path(f.home))
	if r := recs[len(recs)-1]; r.Outcome() != "rolled_back" {
		t.Errorf("record = %+v", r)
	}
}

// A failed deploy that left the service healthy keeps its own error and
// does not roll back.
func TestFailedDeployCommandThatStaysHealthyDoesNotRollBack(t *testing.T) {
	f := newRollbackFixture(t)
	if err := runDeploy(f.ctx, []string{"proj", "prod", "job"}); err != nil {
		t.Fatalf("first deploy: %v\n%s", err, f.out)
	}
	f.setAfter(t, "false")
	f.commit(t, "good again")
	err := runDeploy(f.ctx, []string{"proj", "prod", "job"})
	if err == nil || strings.Contains(err.Error(), "rolled back") || strings.Contains(err.Error(), "health check failed") {
		t.Fatalf("err = %v\n%s", err, f.out)
	}
	recs, _, _ := history.Read(history.Path(f.home))
	if r := recs[len(recs)-1]; r.Outcome() != "failed" || r.RolledBackTo != "" {
		t.Errorf("record = %+v", r)
	}
}

func (f *rollbackFixture) setAfter(t *testing.T, after string) {
	t.Helper()
	path := filepath.Join(f.ctx.Cfg.RegistryPath, "prod.yaml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	s := strings.Replace(string(b), "after: cat state.txt > after.log", "after: "+after, 1)
	if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	f.ctx.reg = nil
}
