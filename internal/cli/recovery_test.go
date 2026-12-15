package cli

import (
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/shellquote"
)

const previousDeploy = "bb11111111111111"

var previousCommit = strings.Repeat("a", 40)
var deployedCommit = strings.Repeat("b", 40)

type recoveryFixture struct {
	lock      *boxLock
	marker    string
	evidence  string
	installed string
}

func fixtureRecovery(t *testing.T, path string) recoveryFixture {
	t.Helper()
	installRestartFixtures(t)
	dir := guardedBoxMark(t, "")
	lock := &boxLock{
		key:         "proj.prod.job",
		service:     "proj/prod/job",
		deployID:    guardDeploy,
		revision:    deployedCommit,
		restartUnit: guardUnit,
	}
	svc := &registry.Service{Name: "job", Deploy: &registry.Deploy{Method: "files", Path: path, Rollback: true}}
	lock.prepareRecovery(svc, previousCommit)
	if lock.recovery == nil {
		t.Fatal("reviewed fixture did not qualify to capture recovery evidence")
	}
	return recoveryFixture{
		lock:      lock,
		marker:    filepath.Join(dir, "proj.prod.job.marker"),
		evidence:  filepath.Join(dir, "proj.prod.job.recovery"),
		installed: filepath.Join(path, "REVISION"),
	}
}

func fixtureWrite(t *testing.T, path, data string) {
	t.Helper()
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
}

func fixtureRead(t *testing.T, path string) string {
	t.Helper()
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func (f recoveryFixture) deploy(t *testing.T, marker, installed string) {
	t.Helper()
	if marker != "" {
		fixtureWrite(t, f.marker, marker)
	}
	if installed != "" {
		fixtureWrite(t, f.installed, installed+"\n")
	}
	command := "printf '%s\\n' " + shellquote.Quote(deployedCommit) + " >" + shellquote.Quote(f.installed)
	if _, err := output(lockedShell([]string{"sh", "-c", command}, f.lock)); err != nil {
		t.Fatalf("fixture deploy failed: %v", err)
	}
	if got := fixtureRead(t, f.installed); got != deployedCommit+"\n" {
		t.Fatalf("installed revision = %q", got)
	}
}

func passedPredecessor() string {
	return "proj/prod/job " + previousCommit + " " + previousDeploy + " passed:job.service\n"
}

func expectedRecovery(state string) string {
	return strings.Join([]string{"v1", "proj/prod/job", guardDeploy, deployedCommit, previousDeploy, previousCommit, guardUnit}, " ") +
		"\n" + state + "\n"
}

func TestRecoveryAttestsOnlyFromAnInstalledPassedPredecessor(t *testing.T) {
	for _, c := range []struct {
		name      string
		marker    string
		installed string
		captured  bool
	}{
		{"exact predecessor", passedPredecessor(), previousCommit, true},
		{"no predecessor", "", previousCommit, false},
		{"legacy predecessor", strings.Replace(passedPredecessor(), " passed:job.service", "", 1), previousCommit, false},
		{"active watch", strings.Replace(passedPredecessor(), "passed:", "pending:", 1), previousCommit, false},
		{"other unit", strings.Replace(passedPredecessor(), "job.service", "another.service", 1), previousCommit, false},
		{"other service", strings.Replace(passedPredecessor(), "proj/prod/job", "proj/prod/another", 1), previousCommit, false},
		{"other revision installed", passedPredecessor(), strings.Repeat("c", 40), false},
		{"no installed revision", passedPredecessor(), "", false},
		{"malformed predecessor", passedPredecessor() + "unexpected\n", previousCommit, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			f := fixtureRecovery(t, t.TempDir())
			f.deploy(t, c.marker, c.installed)
			if c.captured {
				if got := fixtureRead(t, f.evidence); got != expectedRecovery("pending") {
					t.Fatalf("candidate = %q", got)
				}
			} else if _, err := os.Stat(f.evidence); !os.IsNotExist(err) {
				t.Fatalf("ineligible predecessor has recovery evidence: %v", err)
			}
		})
	}
}

func TestRecoveryAttestationNeedsTheSamePendingAttemptUnderLock(t *testing.T) {
	for _, c := range []struct {
		name string
		edit func(recoveryFixture, *testing.T)
		code int
	}{
		{"successor", func(f recoveryFixture, t *testing.T) {
			fixtureWrite(t, f.marker, strings.Replace(fixtureRead(t, f.marker), guardDeploy, "ca11111111111111", 1))
		}, exitSuperseded},
		{"already passed", func(f recoveryFixture, t *testing.T) {
			fixtureWrite(t, f.marker, strings.Replace(fixtureRead(t, f.marker), "pending:", "passed:", 1))
		}, exitWatchIncomplete},
		{"different captured revision", func(f recoveryFixture, t *testing.T) {
			fixtureWrite(t, f.evidence, strings.Replace(fixtureRead(t, f.evidence), previousCommit, strings.Repeat("c", 40), 1))
		}, exitWatchIncomplete},
		{"contended", func(f recoveryFixture, t *testing.T) {
			lockPath := strings.TrimSuffix(f.marker, ".marker") + ".lock"
			lock, err := os.Open(lockPath)
			if err != nil {
				t.Fatal(err)
			}
			t.Cleanup(func() { _ = lock.Close() })
			if err = syscall.Flock(int(lock.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
				t.Fatal(err)
			}
		}, exitLockTimeout},
	} {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			f := fixtureRecovery(t, t.TempDir())
			f.deploy(t, passedPredecessor(), previousCommit)
			c.edit(f, t)
			before := fixtureRead(t, f.evidence)
			if _, err := output(f.lock.attestRollbackFailure(time.Now())); exitCode(restartError(err)) != c.code {
				t.Fatalf("finalization error = %v, want exit %d", err, c.code)
			}
			if got := fixtureRead(t, f.evidence); got != before {
				t.Fatalf("refused finalization changed evidence to %q", got)
			}
		})
	}
}

func TestRollbackFailedWatchAttestsTheExactPublishedAttempt(t *testing.T) {
	watch := newWatchFixture(t)
	reg, err := watch.ctx.Registry()
	if err != nil {
		t.Fatal(err)
	}
	svc := reg.Envs[0].Services[0]
	f := fixtureRecovery(t, svc.Deploy.Path)
	f.deploy(t, passedPredecessor(), previousCommit)
	rec := history.Record{
		ID: guardDeploy, Project: "proj", Env: "prod", Service: "job",
		Watch: &history.Watch{State: history.WatchWatching},
	}
	var published history.Record
	watch.ctx.PublishDeploy = func(r history.Record) error {
		if got := fixtureRead(t, f.evidence); got != expectedRecovery("pending") {
			t.Fatalf("published watch after the evidence write: %q", got)
		}
		published = r
		return nil
	}
	run := &watched{
		svc: svc, rec: rec, lock: f.lock, done: true,
		result: history.ResultRollbackFailed, reason: "fixture rollback failure",
	}
	watch.ctx.finishWatch(run, watchOpts{}, time.Second)
	if published.Watch == nil || published.Watch.Result != history.ResultRollbackFailed ||
		published.Watch.FinishedAt == nil || published.ID != guardDeploy {
		t.Fatalf("published watch = %+v", published)
	}
	want := expectedRecovery("rollback_failed " + published.Watch.FinishedAt.UTC().Format(time.RFC3339Nano))
	if got := fixtureRead(t, f.evidence); got != want {
		t.Fatalf("terminal evidence = %q, want %q", got, want)
	}
	if _, err := output(f.lock.attestRollbackFailure(published.Watch.FinishedAt.Add(time.Second))); exitCode(restartError(err)) != exitWatchIncomplete {
		t.Fatalf("replay finalization = %v", err)
	}
	if got := fixtureRead(t, f.evidence); got != want {
		t.Fatalf("replay changed terminal evidence to %q", got)
	}
	if got := fixtureRead(t, f.installed); got != deployedCommit+"\n" {
		t.Fatalf("attestation changed installed revision to %q", got)
	}
}

func TestGuardedFilesDeployPreservesPredecessorWhenRollbackCommandFails(t *testing.T) {
	f := newWatchFixture(t)
	installRestartFixtures(t)
	f.setManifest(t, "services:", "machines:\n  - {name: box, class: internal, provider: physical}\nservices:")
	f.setManifest(t, "    host: box", "    host: box\n    machine: box")
	ops := filepath.Join(f.ctx.Cfg.RegistryPath, "ops")
	if err := os.Mkdir(ops, 0o700); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, filepath.Join(ops, "review-policy.yaml"),
		"guarded_restarts:\n  proj/prod/job: {machine: box, user: me, unit: job.service}\n")
	f.probeSequence(nil, nil)
	if err := f.deploy(t, "--watch=250ms"); err != nil {
		t.Fatalf("predecessor watch: %v\n%s", err, f.out)
	}
	previous := f.joined(t)
	if previous.Watch == nil || previous.Watch.Result != history.ResultPassed || previous.Revision != f.commits[1] {
		t.Fatalf("predecessor = %+v", previous)
	}

	f.commit(t, "good pending deployment")
	f.setManifest(t, "after: cat state.txt > after.log",
		`after: test "$(cat REVISION)" != `+previous.Revision+" && cat state.txt > after.log")
	f.probes = 0
	f.probeSequence([]bool{false, false, false}, nil)
	if err := f.deploy(t, "--watch=250ms"); exitCode(err) != ExitRollbackFailed {
		t.Fatalf("watch = %v\n%s", err, f.out)
	}
	failed := f.joined(t)
	if failed.Watch == nil || failed.Watch.Result != history.ResultRollbackFailed || failed.Watch.FinishedAt == nil ||
		failed.Watch.RolledBackTo != "" || failed.ID == previous.ID || failed.Revision != f.commits[2] ||
		!strings.Contains(failed.Watch.Reason, "target="+previous.Revision+" observed="+f.read(t, "REVISION")) {
		t.Fatalf("failed watch = %+v, watch = %+v", failed, failed.Watch)
	}
	want := strings.Join([]string{
		"v1", "proj/prod/job", failed.ID, failed.Revision, previous.ID, previous.Revision, guardUnit,
	}, " ") + "\nrollback_failed " + failed.Watch.FinishedAt.UTC().Format(time.RFC3339Nano) + "\n"
	path := filepath.Join(os.Getenv("HOME"), ".houseparty", "deploys", "proj.prod.job.recovery")
	if got := fixtureRead(t, path); got != want {
		t.Fatalf("failed rollback evidence = %q, want %q", got, want)
	}
	info, err := os.Stat(path)
	if err != nil || info.Mode().Perm() != 0o600 {
		t.Fatalf("expected private recovery evidence: %+v %v", info, err)
	}
}
