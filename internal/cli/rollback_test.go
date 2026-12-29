package cli

import (
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/leadtime"
	"github.com/madelinecameron/houseparty/internal/metrics"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/secrets"
	"github.com/madelinecameron/houseparty/internal/shellquote"
)

// localSSH puts an ssh on PATH that runs the remote command on this machine,
// so a files deploy, its health check and its rollback all really happen,
// into a temp dir.
func localSSH(t *testing.T) {
	t.Helper()
	installBoxFlock(t)
	dir := t.TempDir()
	script := "#!/bin/sh\nfor a; do last=$a; done\nexec sh -c \"$last\"\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HOME", t.TempDir())
}

// The shell keeps FD 9 open after this child locks it.
func TestBoxFlockFixture(t *testing.T) {
	if os.Getenv("HOUSEPARTY_FLOCK_FIXTURE") != "1" {
		return
	}
	if err := syscall.Flock(9, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
}

func installBoxFlock(t *testing.T) {
	t.Helper()
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	installTestCommand(t, "flock", "GORACE=atexit_sleep_ms=0 HOUSEPARTY_FLOCK_FIXTURE=1 "+shellquote.Quote(exe)+" -test.run='^TestBoxFlockFixture$' >/dev/null")
}

func installTestCommand(t *testing.T, name, script string) {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script+"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// beforeBoxLock pauses the first deploy just before flock. Other deployments
// can take the same lock while it waits and finish before it is released.
func beforeBoxLock(t *testing.T) (wait, release func()) {
	t.Helper()
	flock, err := exec.LookPath("flock")
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	installTestCommand(t, "flock", `dir=`+shellquote.Quote(dir)+`
		if mkdir "$dir/waiting" 2>/dev/null; then
			while [ ! -f "$dir/release" ]; do sleep 0.01; done
		fi
		exec `+shellquote.Quote(flock)+` "$@"`)
	release = func() {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, "release"), nil, 0o600); err != nil {
			t.Error(err)
		}
	}
	wait = func() {
		t.Helper()
		deadline := time.Now().Add(5 * time.Second)
		for time.Now().Before(deadline) {
			if _, err := os.Stat(filepath.Join(dir, "waiting")); err == nil {
				return
			}
			time.Sleep(5 * time.Millisecond)
		}
		t.Fatal("deploy did not reach the lock")
	}
	return wait, release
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

func TestRollbackDeployRefusesStalePredecessor(t *testing.T) {
	f := newRollbackFixture(t)
	args := []string{"proj", "prod", "job"}
	if err := runDeploy(f.ctx, args); err != nil {
		t.Fatalf("first deploy: %v\n%s", err, f.out)
	}
	f.commit(t, "bad")

	wait, release := beforeBoxLock(t)
	defer release()
	older := *f.ctx
	older.Out, older.Err, older.PushMetrics = io.Discard, io.Discard, nil
	done := make(chan error, 1)
	go func() { done <- runDeploy(&older, args) }()
	wait()

	f.commit(t, "good successor")
	if err := runDeploy(f.ctx, args); err != nil {
		t.Fatalf("intervening deploy: %v\n%s", err, f.out)
	}
	newerMarker := homeFile(t, ".houseparty/deploys/proj.prod.job.marker")
	release()
	err := <-done
	if err == nil || !strings.Contains(err.Error(), "rollback baseline changed") {
		t.Fatalf("stale deploy = %v", err)
	}
	if got := f.read(t, "REVISION"); got != f.commits[2] || f.read(t, "after.log") != "good successor" {
		t.Fatalf("stale deploy changed the successor revision: %s", got)
	}
	if got := homeFile(t, ".houseparty/deploys/proj.prod.job.marker"); got != newerMarker {
		t.Fatalf("stale deploy changed the successor marker: %q", got)
	}
}

func TestRollbackRequiresFlock(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	dir := t.TempDir()
	mkdir, err := exec.LookPath("mkdir")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mkdir, filepath.Join(dir, "mkdir")); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	lock := &boxLock{key: "proj.prod.job", deployID: "attempt", requireLock: true}
	cmd := lockedShell([]string{"/bin/sh", "-c", "exit 99"}, lock)
	_, err = output(append([]string{"/bin/sh"}, cmd[1:]...))
	if !hasBoxExit(err, exitLockUnavailable) {
		t.Fatalf("deploy without flock = %v", err)
	}
	cmd = lockedShell([]string{"/bin/sh", "-c", "exit 99"}, lock.forAttempt())
	_, err = output(append([]string{"/bin/sh"}, cmd[1:]...))
	if !hasBoxExit(err, exitLockUnavailable) {
		t.Fatalf("rollback without flock = %v", err)
	}
}

func TestUnhealthyFilesDeployKeepsChangedMigrations(t *testing.T) {
	f := newRollbackFixture(t)
	if err := runDeploy(f.ctx, []string{"proj", "prod", "job"}); err != nil {
		t.Fatalf("first deploy: %v\n%s", err, f.out)
	}
	f.setAfter(t, "cat state.txt > after.log\n      migrations: [state.txt]")
	f.commit(t, "bad")
	err := runDeploy(f.ctx, []string{"proj", "prod", "job"})
	if err == nil || !strings.Contains(err.Error(), "files declared in deploy.migrations changed") {
		t.Fatalf("deploy = %v\n%s", err, f.out)
	}
	if got := f.read(t, "REVISION"); got != f.commits[1] {
		t.Fatalf("revision = %s, want the deployed revision", got)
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

// Image ids in the compose fixture: a = what ran before, b = a new image whose
// service is unhealthy, c = a new image that works.
const (
	imgA = "sha256:a000000000000000000000000000000000000000000000000000000000000000"
	imgC = "sha256:a00000000000000000000000000000000000000000000000000000000000000c"
	imgP = "sha256:a00000000000000000000000000000000000000000000000000000000000000f"
	imgB = "sha256:b000000000000000000000000000000000000000000000000000000000000000"
	imgD = "sha256:b00000000000000000000000000000000000000000000000000000000000000c"
	imgG = "sha256:c000000000000000000000000000000000000000000000000000000000000000"
	imgH = "sha256:c00000000000000000000000000000000000000000000000000000000000000c"
)

// composeFixture has an app that depends on connectors and Postgres. The
// app and connectors share a tag. Its fake Docker keeps each service's container
// image and each tag in files under state, and its `up` recreates every
// service whose tag now names another image, as compose does for the
// dependencies of the service it starts. The health check fails while any
// container runs a sha256:b... image.
type composeFixture struct {
	ctx   *Context
	out   *bytes.Buffer
	home  string
	state string
	path  string
}

func newComposeFixture(t *testing.T) *composeFixture {
	t.Helper()
	f := &composeFixture{home: isolatedHome(t), state: t.TempDir(), path: t.TempDir()}
	localSSH(t)
	bin := t.TempDir()
	for dir, files := range map[string]map[string]string{
		"img":  {"app": imgA, "connectors": imgC, "postgres": imgP},
		"ref":  {"app": "acme/app:main", "connectors": "acme/connectors:main", "postgres": "postgres:16"},
		"tags": {"acme_app_main": imgA, "acme_connectors_main": imgC, "postgres_16": imgP},
	} {
		for name, v := range files {
			f.write(t, filepath.Join(dir, name), v)
		}
	}
	fake := `#!/bin/sh
S=` + f.state + `
echo "$*" >>"$S/calls"
enc() { printf '%s' "$1" | tr '/:' '__'; }
case "$1" in
compose)
  case "$2 $3" in
  "up --dry-run"|"config --quiet") exit 0 ;;
  "pull "*) for s in app connectors; do [ ! -f "$S/new/$s" ] || cp "$S/new/$s" "$S/tags/$(enc "$(cat "$S/ref/$s")")"; done ;;
  "up -d")
    for s in app connectors postgres; do
      t=$(cat "$S/tags/$(enc "$(cat "$S/ref/$s")")")
      [ "$t" = "$(cat "$S/img/$s")" ] || { echo "$t" >"$S/img/$s"; echo "recreated $s" >>"$S/calls"; }
    done
    touch "$S/up-ran"
    if [ -f "$S/fail-up" ] && grep -q '^sha256:b' "$S/img/connectors"; then echo "dependency connectors is unhealthy" >&2; exit 1; fi ;;
  "ps -a")
    if [ -f "$S/needs-include" ] && [ ! -f included.yaml ]; then echo "missing included.yaml" >&2; exit 1; fi
    if [ -n "$5" ]; then echo "cid-$5"; exit 0; fi
    if [ -f "$S/fail-read" ] && [ -f "$S/up-ran" ]; then echo "cannot connect to the docker daemon" >&2; exit 1; fi
    printf 'cid-app\ncid-connectors\ncid-postgres\n' ;;
  esac ;;
inspect)
  s=${4#cid-}
  case "$3" in
  *com.docker.compose.service*) echo "$s $(cat "$S/img/$s")" ;;
  "{{.Config.Image}}") cat "$S/ref/$s" ;;
  "{{.Image}}") cat "$S/img/$s" ;;
  esac ;;
image) cat "$S/tags/$(enc "$5")" ;;
tag) echo "$2" >"$S/tags/$(enc "$3")" ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	manifest := `project: proj
env: prod
services:
  - name: web
    role: app
    connect: ssh
    host: box
    user: me
    health:
      cmd: "! grep -q '^sha256:b' ` + f.state + `/img/*"
    deploy:
      method: compose
      path: ` + f.path + `
      service: app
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
		PushMetrics: func(history.Record, *leadtime.Report) error { return nil },
	}
	return f
}

func (f *composeFixture) extendDeploy(t *testing.T, yaml string) {
	t.Helper()
	path := filepath.Join(f.ctx.Cfg.RegistryPath, "prod.yaml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, append(b, yaml...), 0o600); err != nil {
		t.Fatal(err)
	}
	f.ctx.reg = nil
}

func (f *composeFixture) write(t *testing.T, name, v string) {
	t.Helper()
	path := filepath.Join(f.state, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(v+"\n"), 0o644); err != nil {
		t.Fatal(err)
	}
}

func (f *composeFixture) read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.state, name))
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(b))
}

// rollbackCalls is what the fake docker saw from the first tag on: the
// rollback's part of the calls.
func (f *composeFixture) rollbackCalls(t *testing.T) string {
	t.Helper()
	calls := f.read(t, "calls")
	if i := strings.Index(calls, "\ntag "); i >= 0 {
		return calls[i+1:]
	}
	return ""
}

func (f *composeFixture) lastRecord(t *testing.T) history.Record {
	t.Helper()
	recs, _, _ := history.Read(history.Path(f.home))
	if len(recs) == 0 {
		t.Fatal("no history record")
	}
	return recs[len(recs)-1]
}

// assertBothBack checks the rollback of a deploy that replaced app and
// connectors: both previous images tagged, then one `up` of app, and
// postgres left alone.
func (f *composeFixture) assertBothBack(t *testing.T) {
	t.Helper()
	calls := f.rollbackCalls(t)
	for _, want := range []string{"tag " + imgA + " acme/app:main", "tag " + imgC + " acme/connectors:main"} {
		if !strings.Contains(calls, want) {
			t.Errorf("rollback calls lack %q:\n%s", want, calls)
		}
	}
	if n := strings.Count(calls, "compose up -d --pull never app\n"); n != 1 || strings.Count(calls, "compose up") != 1 {
		t.Errorf("want one `up -d --pull never app`, calls:\n%s", calls)
	}
	if i, j := strings.Index(calls, "tag "+imgC), strings.Index(calls, "compose up"); i > j {
		t.Errorf("every tag must come before the up:\n%s", calls)
	}
	if strings.Contains(calls, "postgres") {
		t.Errorf("postgres kept its image; it must not be tagged or recreated:\n%s", calls)
	}
	for s, want := range map[string]string{"app": imgA, "connectors": imgC, "postgres": imgP} {
		if got := f.read(t, "img/"+s); got != want {
			t.Errorf("%s runs %s, want %s", s, got, want)
		}
	}
	if got := f.read(t, "tags/acme_connectors_main"); got != imgC {
		t.Errorf("the connectors tag names %s; it must stay on the previous %s", got, imgC)
	}
	if r := f.lastRecord(t); r.Outcome() != "rolled_back" || r.RolledBackTo != "app="+imgA+",connectors="+imgC {
		t.Errorf("record = %+v", r)
	}
}

func TestComposeRollbackPutsBackReplacedDependencies(t *testing.T) {
	f := newComposeFixture(t)
	f.write(t, "new/app", imgB)
	f.write(t, "new/connectors", imgD)
	err := runDeploy(f.ctx, []string{"proj", "prod", "web"})
	if err == nil || !strings.Contains(err.Error(), "rolled back to 2 services' previous images") {
		t.Fatalf("err = %v\n%s", err, f.out)
	}
	f.assertBothBack(t)
}

func TestComposeDeployRefusesStaleDependencyBaseline(t *testing.T) {
	f := newComposeFixture(t)
	f.write(t, "new/app", imgB)
	wait, release := beforeBoxLock(t)
	defer release()
	done := make(chan error, 1)
	go func() { done <- runDeploy(f.ctx, []string{"proj", "prod", "web"}) }()
	wait()

	f.write(t, "img/connectors", imgD)
	release()
	if err := <-done; err == nil || !strings.Contains(err.Error(), "rollback baseline changed") {
		t.Fatalf("stale deploy = %v\n%s", err, f.out)
	}
	if calls := f.read(t, "calls"); strings.Contains(calls, "compose up") || strings.Contains(calls, "compose pull") {
		t.Fatalf("the stale deploy changed the project:\n%s", calls)
	}
}

func TestComposeDeployCanBootstrapManagedComposeFiles(t *testing.T) {
	f := newComposeFixture(t)
	include := filepath.Join(t.TempDir(), "included.yaml")
	if err := os.WriteFile(include, []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	f.extendDeploy(t, "      files:\n        - src: "+include+"\n          dest: included.yaml\n")
	f.write(t, "needs-include", "")
	f.write(t, "new/app", imgB)

	err := runDeploy(f.ctx, []string{"proj", "prod", "web"})
	if err == nil || !strings.Contains(err.Error(), "nothing to roll back to") ||
		!strings.Contains(f.out.String(), "managed deploy files are missing") {
		t.Fatalf("bootstrap = %v\n%s", err, f.out)
	}
	if got := f.read(t, "img/app"); got != imgB {
		t.Fatalf("deployed app = %s, want %s", got, imgB)
	}
	if _, err := os.Stat(filepath.Join(f.path, "included.yaml")); err != nil {
		t.Fatal(err)
	}
}

func TestComposeMigrationRequiresRollbackCompatibility(t *testing.T) {
	for _, explicit := range []bool{false, true} {
		name := "unknown"
		if explicit {
			name = "explicitly compatible"
		}
		t.Run(name, func(t *testing.T) {
			f := newComposeFixture(t)
			f.extendDeploy(t, "      migrate: migrate\n")
			wantImage, wantMessage := imgB, "migration compatibility is unknown"
			if explicit {
				f.extendDeploy(t, "      migrations: none\n")
				wantImage, wantMessage = imgA, "rolled back to "
			}
			f.write(t, "new/app", imgB)
			err := runDeploy(f.ctx, []string{"proj", "prod", "web"})
			if err == nil || !strings.Contains(err.Error(), wantMessage) {
				t.Fatalf("deploy = %v\n%s", err, f.out)
			}
			if got := f.read(t, "img/app"); got != wantImage {
				t.Fatalf("app = %s, want %s", got, wantImage)
			}
		})
	}
}

// compose `up` stops with an error when a dependency is unhealthy, after it
// has already recreated app; the deploy command fails and the same rollback
// runs.
func TestComposeRollbackAfterUpFailsOnAnUnhealthyDependency(t *testing.T) {
	f := newComposeFixture(t)
	f.write(t, "new/app", imgB)
	f.write(t, "new/connectors", imgD)
	f.write(t, "fail-up", "")
	err := runDeploy(f.ctx, []string{"proj", "prod", "web"})
	if err == nil || !strings.Contains(err.Error(), "and the health check failed after it") || !strings.Contains(err.Error(), "rolled back") {
		t.Fatalf("err = %v\n%s", err, f.out)
	}
	f.assertBothBack(t)
}

// When the deploy replaced only app, the rollback is the one it was before
// this change: app's bare image id, app alone tagged.
func TestComposeRollbackOfOnlyTheNamedService(t *testing.T) {
	f := newComposeFixture(t)
	f.write(t, "new/app", imgB)
	err := runDeploy(f.ctx, []string{"proj", "prod", "web"})
	if err == nil || !strings.Contains(err.Error(), "rolled back to "+imgA[:19]) {
		t.Fatalf("err = %v\n%s", err, f.out)
	}
	calls := f.rollbackCalls(t)
	if strings.Contains(calls, "connectors") || strings.Contains(calls, "postgres") || strings.Count(calls, "compose up -d --pull never app\n") != 1 {
		t.Errorf("only app goes back, calls:\n%s", calls)
	}
	if r := f.lastRecord(t); r.Outcome() != "rolled_back" || r.RolledBackTo != imgA {
		t.Errorf("record = %+v", r)
	}
}

// If the images cannot be read after the deploy, houseparty warns and rolls
// back app alone, as it did before.
func TestComposeRollbackWhenTheSecondReadFails(t *testing.T) {
	f := newComposeFixture(t)
	f.write(t, "new/app", imgB)
	f.write(t, "new/connectors", imgD)
	f.write(t, "fail-read", "")
	err := runDeploy(f.ctx, []string{"proj", "prod", "web"})
	if err == nil || !strings.Contains(err.Error(), "rolled back to "+imgA[:19]) {
		t.Fatalf("err = %v\n%s", err, f.out)
	}
	if !strings.Contains(f.out.String(), "could not read which services the deploy of web replaced, so a rollback puts back app alone") {
		t.Errorf("want a warning:\n%s", f.out)
	}
	calls := f.rollbackCalls(t)
	if !strings.Contains(calls, "tag "+imgA+" acme/app:main") || strings.Contains(calls, "tag "+imgC) {
		t.Errorf("only app is tagged, calls:\n%s", calls)
	}
	if r := f.lastRecord(t); r.RolledBackTo != imgA {
		t.Errorf("record = %+v", r)
	}
}

// A deploy that starts healthy and then fails its watch rolls back to the
// same target: app and the connectors it replaced.
func TestComposeWatchRollbackPutsBackReplacedDependencies(t *testing.T) {
	f := newComposeFixture(t)
	f.write(t, "new/app", imgG)
	f.write(t, "new/connectors", imgH)
	f.ctx.WatchEvery = 5 * time.Millisecond
	f.ctx.BoxReachable = func(*registry.Service) bool { return true }
	probes := 0
	f.ctx.WatchProbe = func(*registry.Service) error {
		if probes++; probes <= 3 {
			return errors.New("502 Bad Gateway")
		}
		return nil
	}
	err := runDeploy(f.ctx, []string{"proj", "prod", "web", "--watch=5s"})
	if code := exitCode(err); code != ExitRolledBack {
		t.Fatalf("exit %d, err = %v\n%s", code, err, f.out)
	}
	calls := f.rollbackCalls(t)
	for _, want := range []string{"tag " + imgA + " acme/app:main", "tag " + imgC + " acme/connectors:main", "compose up -d --pull never app"} {
		if !strings.Contains(calls, want) {
			t.Errorf("rollback calls lack %q:\n%s", want, calls)
		}
	}
	if strings.Contains(calls, "postgres") {
		t.Errorf("postgres must stay as it is:\n%s", calls)
	}
	recs, _, _ := history.Read(history.Path(f.home))
	j := history.Join(recs, time.Now())
	if r := j[len(j)-1]; r.Watch == nil || r.Watch.Result != history.ResultRolledBack || r.RolledBackTo != "app="+imgA+",connectors="+imgC {
		t.Errorf("joined deploy = %+v, watch = %+v", r, r.Watch)
	}
}
