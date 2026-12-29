package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/leadtime"
	"github.com/madelinecameron/houseparty/internal/registry"
)

type watchFixture struct {
	*rollbackFixture
	probes int
}

// newWatchFixture deploys the good first commit without a watch, so a
// rollback has something to go back to, then commits a second revision whose
// real health check still passes. Tests decide what the watch probes see.
func newWatchFixture(t *testing.T) *watchFixture {
	t.Helper()
	f := &watchFixture{rollbackFixture: newRollbackFixture(t)}
	if err := runDeploy(f.ctx, []string{"proj", "prod", "job"}); err != nil {
		t.Fatalf("first deploy: %v\n%s", err, f.out)
	}
	f.commit(t, "good, again")
	f.ctx.WatchEvery = 5 * time.Millisecond
	f.ctx.BoxReachable = func(*registry.Service) bool { return true }
	return f
}

// probeSequence makes the watch see these answers in order (true = healthy),
// then healthy for good. at runs before the probe of that number, from 1.
func (f *watchFixture) probeSequence(answers []bool, at map[int]func()) {
	f.ctx.WatchProbe = func(*registry.Service) error {
		f.probes++
		if fn := at[f.probes]; fn != nil {
			fn()
		}
		if f.probes <= len(answers) && !answers[f.probes-1] {
			return errors.New("http https://job/health: 502 Bad Gateway")
		}
		return nil
	}
}

func (f *watchFixture) deploy(t *testing.T, extra ...string) error {
	t.Helper()
	return runDeploy(f.ctx, append([]string{"proj", "prod", "job"}, extra...))
}

func (f *watchFixture) joined(t *testing.T) history.Record {
	t.Helper()
	recs, _, _ := history.Read(history.Path(f.home))
	j := history.Join(recs, time.Now())
	return j[len(j)-1]
}

func (f *watchFixture) setManifest(t *testing.T, old, repl string) {
	t.Helper()
	path := filepath.Join(f.ctx.Cfg.RegistryPath, "prod.yaml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(strings.Replace(string(b), old, repl, 1)), 0o600); err != nil {
		t.Fatal(err)
	}
	f.ctx.reg = nil
}

func TestWatchPassesAfterACleanWindow(t *testing.T) {
	f := newWatchFixture(t)
	f.probeSequence(nil, nil)
	if err := f.deploy(t, "--watch=500ms"); err != nil {
		t.Fatalf("%v\n%s", err, f.out)
	}
	if f.probes < 2 {
		t.Errorf("probed %d times; the watch must keep probing until the window ends", f.probes)
	}
	r := f.joined(t)
	if r.Watch == nil || r.Watch.State != history.WatchDone || r.Watch.Result != history.ResultPassed {
		t.Errorf("joined deploy = %+v", r)
	}
	if got := deployResult(r); !strings.Contains(got, "watch passed") {
		t.Errorf("history shows %q", got)
	}
}

func TestWatchToleratesTwoFailuresInARow(t *testing.T) {
	f := newWatchFixture(t)
	f.probeSequence([]bool{false, false, true, false, false, true}, nil)
	if err := f.deploy(t, "--watch=150ms"); err != nil {
		t.Fatalf("%v\n%s", err, f.out)
	}
	if got := f.read(t, "REVISION"); got != f.commits[1] {
		t.Errorf("REVISION = %s; two failures in a row must not revert", got)
	}
}

func TestWatchRollsBackAfterThreeFailuresInARow(t *testing.T) {
	f := newWatchFixture(t)
	old := f.retiring(t)
	f.commit(t, "good, third")
	f.probeSequence([]bool{false, true, false, false, false}, nil)

	err := f.deploy(t, "--watch=5s", "--work-ref", "DD-12")
	if code := exitCode(err); code != ExitRolledBack {
		t.Fatalf("exit %d, err = %v\n%s", code, err, f.out)
	}
	if f.probes != 5 {
		t.Errorf("probed %d times; a rolled back service is no longer watched", f.probes)
	}
	good := f.commits[0]
	if got := f.read(t, "REVISION"); got != good {
		t.Errorf("REVISION = %s, want the rolled back %s", got, good)
	}
	if _, err := os.Stat(old); err != nil {
		t.Errorf("retire must not run after a rollback: %v", err)
	}
	r := f.joined(t)
	if r.Revision != f.commits[2] || r.WorkRef != "DD-12" || r.Watch == nil || r.Watch.RolledBackTo != good || !strings.Contains(r.Watch.Reason, "3 failed probes") {
		t.Fatalf("unexpected rollback record: %+v", r)
	}
	if r.Watch == nil || r.Watch.Result != history.ResultRolledBack {
		t.Errorf("joined deploy = %+v", r)
	}
}

func TestWatchLeavesChangedMigrationsInPlace(t *testing.T) {
	f := newWatchFixture(t)
	f.setAfter(t, "cat state.txt > after.log\n      migrations: [state.txt]")
	f.probeSequence([]bool{false, false, false}, nil)

	err := f.deploy(t, "--watch=5s")
	if exitCode(err) != ExitWatchFailed || !strings.Contains(err.Error(), "files declared in deploy.migrations changed") {
		t.Fatalf("watch = %v\n%s", err, f.out)
	}
	if got := f.read(t, "REVISION"); got != f.commits[1] {
		t.Fatalf("revision = %s, want the deployed revision", got)
	}
}

func TestPassedWatchRetiresAfterHealthChecks(t *testing.T) {
	f := newWatchFixture(t)
	old := f.retiring(t)
	f.probeSequence(nil, map[int]func(){1: func() {
		if _, err := os.Stat(old); err != nil {
			t.Errorf("retire ran before the watch passed: %v", err)
		}
	}})
	if err := f.deploy(t, "--watch=30ms"); err != nil {
		t.Fatalf("%v\n%s", err, f.out)
	}
	if _, err := os.Stat(old); !os.IsNotExist(err) {
		t.Errorf("retire must run once the watch passes: %v", err)
	}
}

func TestWatchOnAnUnreachableBoxIsInconclusive(t *testing.T) {
	f := newWatchFixture(t)
	f.probeSequence([]bool{false, false, false, false, false, false, false, false, false, false, false, false, false, false, false, false, false, false, false, false}, nil)
	f.ctx.BoxReachable = func(*registry.Service) bool { return false }
	err := f.deploy(t, "--watch=40ms")
	if code := exitCode(err); code != ExitInconclusive {
		t.Fatalf("exit %d, err = %v\n%s", code, err, f.out)
	}
	if got := f.read(t, "REVISION"); got != f.commits[1] {
		t.Errorf("REVISION = %s; an unreachable box must not be reverted", got)
	}
	if f.joined(t).Watch.Result != history.ResultInconclusive || !strings.Contains(f.joined(t).Watch.Reason, "unreachable") {
		t.Errorf("watch = %+v", f.joined(t).Watch)
	}
}

func TestWatchWithoutRollbackReportsAndKeepsTheRevision(t *testing.T) {
	f := newWatchFixture(t)
	f.setManifest(t, "rollback: true", "rollback: false")
	f.probeSequence([]bool{false, false, false}, nil)
	err := f.deploy(t, "--watch=5s")
	if code := exitCode(err); code != ExitWatchFailed {
		t.Fatalf("exit %d, err = %v\n%s", code, err, f.out)
	}
	if got := f.read(t, "REVISION"); got != f.commits[1] {
		t.Errorf("REVISION = %s; a service without deploy.rollback is not reverted", got)
	}
	if m := f.joined(t).Watch; m.Result != history.ResultFailed || !strings.Contains(m.Reason, "deploy.rollback is off") || m.RolledBackTo != "" {
		t.Errorf("watch = %+v", m)
	}
}

func TestWatchStandsDownWhenTheBoxRunsAnotherRevision(t *testing.T) {
	f := newWatchFixture(t)
	other := f.commits[0]
	f.probeSequence([]bool{false, false, false}, map[int]func(){3: func() {
		if err := os.WriteFile(filepath.Join(f.dest, "REVISION"), []byte(other+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(f.dest, "after.log"), []byte("untouched\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}})
	err := f.deploy(t, "--watch=5s")
	if code := exitCode(err); code != ExitInconclusive {
		t.Fatalf("exit %d, err = %v\n%s", code, err, f.out)
	}
	if got := f.read(t, "after.log"); got != "untouched" {
		t.Errorf("after.log = %q; a superseded watch must not roll back", got)
	}
	if m := f.joined(t).Watch; !strings.Contains(m.Reason, "superseded") {
		t.Errorf("watch = %+v", m)
	}
}

func markerPath(t *testing.T) string {
	t.Helper()
	return filepath.Join(os.Getenv("HOME"), ".houseparty", "deploys", "proj.prod.job.marker")
}

func TestNewerDeployMarkerEndsTheOlderWatch(t *testing.T) {
	f := newWatchFixture(t)
	f.probeSequence(nil, map[int]func(){1: func() {
		b, err := os.ReadFile(markerPath(t))
		if err != nil {
			t.Fatalf("the deploy left no marker: %v", err)
		}
		if fields := strings.Fields(string(b)); len(fields) != 3 || fields[0] != "proj/prod/job" || fields[1] != f.commits[1] {
			t.Errorf("marker = %q", b)
		}
		if err := os.WriteFile(markerPath(t), []byte("proj/prod/job - newer0000000000\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}})
	err := f.deploy(t, "--watch=5s")
	if code := exitCode(err); code != ExitInconclusive {
		t.Fatalf("exit %d, err = %v\n%s", code, err, f.out)
	}
	if f.probes != 1 {
		t.Errorf("probed %d times after the marker changed", f.probes)
	}
	if m := f.joined(t).Watch; m.Reason != "superseded by newer0000000000" {
		t.Errorf("watch = %+v", m)
	}
}

// The marker changes between the third failure and the rollback: the
// rollback re-reads it under the lock and refuses.
func TestRollbackRefusesWhenANewerDeployTookTheBox(t *testing.T) {
	f := newWatchFixture(t)
	f.probeSequence([]bool{false, false, false}, map[int]func(){3: func() {
		if err := os.WriteFile(markerPath(t), []byte("proj/prod/job - newer0000000000\n"), 0o644); err != nil {
			t.Fatal(err)
		}
	}})
	err := f.deploy(t, "--watch=5s")
	if code := exitCode(err); code != ExitInconclusive {
		t.Fatalf("exit %d, err = %v\n%s", code, err, f.out)
	}
	if got := f.read(t, "REVISION"); got != f.commits[1] {
		t.Errorf("REVISION = %s; the guarded rollback must not run", got)
	}
	if m := f.joined(t).Watch; !strings.Contains(m.Reason, "superseded") {
		t.Errorf("watch = %+v", m)
	}
}

func TestFailedDeployWithWatchSkipsProbes(t *testing.T) {
	f := newWatchFixture(t)
	f.commit(t, "bad")
	f.probeSequence(nil, nil)
	err := f.deploy(t, "--watch=5s")
	if code := exitCode(err); code != 1 {
		t.Fatalf("exit %d, err = %v\n%s", code, err, f.out)
	}
	if f.probes != 0 {
		t.Errorf("a failed deploy is not watched")
	}
	if r := f.joined(t); r.Watch != nil {
		t.Errorf("a failed deploy has no watch: %+v", r.Watch)
	}
}

func TestDryRunPrintsTheWatchPlan(t *testing.T) {
	f := newRollbackFixture(t)
	f.ctx.DryRun = true
	if err := runDeploy(f.ctx, []string{"proj", "prod", "job", "--watch=5m"}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"then watches job health every 15s for 5m0s; 3 failed probes in a row roll it back"} {
		if !strings.Contains(f.out.String(), want) {
			t.Errorf("dry run is missing %q:\n%s", want, f.out)
		}
	}
	if _, err := os.Stat(f.dest); !os.IsNotExist(err) {
		t.Errorf("a dry run must not touch the box: %v", err)
	}
}

func TestWatchNeedsAHealthCheck(t *testing.T) {
	f := newRollbackFixture(t)
	path := filepath.Join(f.ctx.Cfg.RegistryPath, "prod.yaml")
	b, _ := os.ReadFile(path)
	s := strings.Replace(string(b), "      rollback: true\n", "", 1)
	s = strings.Replace(s, "    health:\n      cmd: grep -q good "+f.dest+"/state.txt\n", "", 1)
	if err := os.WriteFile(path, []byte(s), 0o600); err != nil {
		t.Fatal(err)
	}
	err := runDeploy(f.ctx, []string{"proj", "prod", "job", "--watch"})
	if err == nil || !strings.Contains(err.Error(), "--watch needs a health check") {
		t.Fatalf("err = %v", err)
	}
}

func TestParseWatchFlags(t *testing.T) {
	cases := []struct {
		in      []string
		rest    []string
		window  time.Duration
		wantErr string
	}{
		{in: []string{"p", "prod", "--watch", "web"}, rest: []string{"p", "prod", "web"}, window: DefaultWatchWindow},
		{in: []string{"--watch=5m", "p", "prod"}, rest: []string{"p", "prod"}, window: 5 * time.Minute},
		{in: []string{"p"}, rest: []string{"p"}},
		{in: []string{"--watch=soon"}, wantErr: "wants a duration"},
	}
	for _, c := range cases {
		args := append([]string(nil), c.in...)
		o, err := parseWatchFlags(&args)
		if c.wantErr != "" {
			if err == nil || !strings.Contains(err.Error(), c.wantErr) {
				t.Errorf("%v: err = %v, want %q", c.in, err, c.wantErr)
			}
			continue
		}
		if err != nil {
			t.Errorf("%v: %v", c.in, err)
			continue
		}
		if strings.Join(args, " ") != strings.Join(c.rest, " ") || o.window != c.window {
			t.Errorf("%v: rest %v window %v", c.in, args, o.window)
		}
	}
}

func TestWatchExitCodes(t *testing.T) {
	for result, want := range map[string]int{
		history.ResultPassed: 0, history.ResultRolledBack: 3, history.ResultRollbackFailed: 4,
		history.ResultInconclusive: 5, history.ResultFailed: 6,
	} {
		if got := watchExitCode(result); got != want {
			t.Errorf("%s: exit %d, want %d", result, got, want)
		}
	}
	if got := worseExit(worseExit(ExitInconclusive, ExitRolledBack), ExitWatchFailed); got != ExitRolledBack {
		t.Errorf("worst of 5, 3, 6 = %d", got)
	}
	if got := worseExit(ExitRolledBack, ExitRollbackFailed); got != ExitRollbackFailed {
		t.Errorf("worst of 3, 4 = %d", got)
	}
	if got := exitCode(&ExitError{Code: 4, Err: errors.New("x")}); got != 4 {
		t.Errorf("exitCode = %d", got)
	}
}

func TestLockedShellMarksAndGuards(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	installBoxFlock(t)
	l := &boxLock{key: "p.prod.web", service: "p/prod/web", deployID: "aaa", revision: "rev1"}
	run := func(l *boxLock, inner string) error {
		argv := lockedShell([]string{"sh", "-c", inner}, l)
		return exec.Command(argv[0], argv[1:]...).Run()
	}
	if err := run(l, "true"); err != nil {
		t.Fatal(err)
	}
	b, _ := os.ReadFile(filepath.Join(os.Getenv("HOME"), ".houseparty", "deploys", "p.prod.web.marker"))
	if string(b) != "p/prod/web rev1 aaa\n" {
		t.Errorf("marker = %q", b)
	}
	if err := run(l.forAttempt(), "true"); err != nil {
		t.Errorf("a rollback of the deploy the marker names must run: %v", err)
	}
	newer := &boxLock{key: l.key, service: l.service, deployID: "bbb"}
	if err := run(newer, "true"); err != nil {
		t.Fatal(err)
	}
	ran := filepath.Join(t.TempDir(), "ran")
	if err := run(l.forAttempt(), "touch "+ran); !isSuperseded(err) {
		t.Errorf("err = %v, want exit %d", err, exitSuperseded)
	}
	if _, err := os.Stat(ran); !os.IsNotExist(err) {
		t.Errorf("the refused rollback ran its command")
	}
	if err := run(l, "exit 7"); err == nil || err.(*exec.ExitError).ExitCode() != 7 {
		t.Errorf("the deploy's own exit code must come through: %v", err)
	}
}

func TestWatchPreservesWorkLinks(t *testing.T) {
	f := newWatchFixture(t)
	f.probeSequence(nil, nil)
	issue := "https://github.com/example/service/issues/31"
	another := "https://github.com/example/service/issues/32"
	pr := "https://github.com/example/service/pull/43"
	if err := f.deploy(t, "--watch=35ms", "--work-ref", issue, "--work-ref", another, "--pr-url", pr); err != nil {
		t.Fatal(err)
	}
	complete := f.joined(t)
	if complete.ID == "" || complete.Watch == nil || complete.Watch.Result != history.ResultPassed || complete.Watch.FinishedAt == nil || !complete.OK {
		t.Fatalf("complete=%+v", complete)
	}
	if complete.WorkRef != issue || complete.PRURL != pr || len(complete.WorkRefs) != 2 ||
		complete.WorkRefs[1] != another {
		t.Fatalf("links lost or replaced: %+v", complete)
	}
}

// historyJSON runs `history --local --json -n 0` and decodes each record into
// a map, so a test sees which keys are present, not just their Go values.
func historyJSON(t *testing.T, ctx *Context, out *bytes.Buffer) []map[string]any {
	t.Helper()
	ctx.JSON = true
	out.Reset()
	if err := runHistory(ctx, []string{"--local", "-n", "0"}); err != nil {
		t.Fatal(err)
	}
	var got []map[string]any
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	return got
}

func TestRolledBackDeployRecordListsItsCommits(t *testing.T) {
	f := newWatchFixture(t)
	f.commit(t, "good, third")
	f.commit(t, "good, fourth")
	shipped := f.commits[1:]
	f.ctx.LeadTime = func(r history.Record, previous string) (*leadtime.Report, error) {
		commits := strings.Fields(gitT(t, f.repo, "rev-list", "--reverse", previous+".."+r.Revision))
		return &leadtime.Report{Commits: commits}, nil
	}
	f.probeSequence([]bool{false, false, false}, nil)

	before := time.Now().UTC()
	if code := exitCode(f.deploy(t, "--watch=5s")); code != ExitRolledBack {
		t.Fatalf("exit %d\n%s", code, f.out)
	}
	got := historyJSON(t, f.ctx, f.out)
	r := got[0]
	want := []any{shipped[0], shipped[1], shipped[2]}
	if !reflect.DeepEqual(r["commits"], want) {
		t.Errorf("commits = %v, want the 3 shipped %v", r["commits"], want)
	}
	if r["revision"] != shipped[2] || r["previous_revision"] != f.commits[0] {
		t.Errorf("revision = %v, previous_revision = %v", r["revision"], r["previous_revision"])
	}
	at, err := time.Parse(time.RFC3339Nano, fmt.Sprint(r["rolled_back_at"]))
	if r["rolled_back"] != true || r["rolled_back_to"] != f.commits[0] || err != nil || at.Before(before) {
		t.Errorf("rolled_back = %v to %v at %v (%v)", r["rolled_back"], r["rolled_back_to"], r["rolled_back_at"], err)
	}
	if r["health_check"] != true {
		t.Errorf("health_check = %v, want true", r["health_check"])
	}

	// The fix-forward ships the rolled back commits again, so its record
	// compares against what the service ran after the rollback.
	f.commit(t, "good, fixed")
	f.probeSequence(nil, nil)
	f.probes = 0
	if err := f.deploy(t, "--watch=30ms"); err != nil {
		t.Fatalf("fix-forward: %v\n%s", err, f.out)
	}
	next := historyJSON(t, f.ctx, f.out)[0]
	want = []any{shipped[0], shipped[1], shipped[2], f.commits[4]}
	if next["previous_revision"] != f.commits[0] || !reflect.DeepEqual(next["commits"], want) {
		t.Errorf("fix-forward previous_revision = %v, commits = %v; want %s and %v",
			next["previous_revision"], next["commits"], f.commits[0], want)
	}
}
