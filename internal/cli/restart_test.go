package cli

import (
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/shellquote"
)

const (
	guardDeploy = "aa11111111111111"
	guardAction = "operator:42/2"
	guardUnit   = "job.service"
)

// The shell retains descriptor 9 after the child takes the real kernel lock.
func TestGuardFlockFixture(t *testing.T) {
	if os.Getenv("HOUSEPARTY_FLOCK_FIXTURE") != "1" {
		return
	}
	if err := syscall.Flock(9, syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
}

func installRestartFixtures(t *testing.T) {
	t.Helper()
	dir := t.TempDir()
	write := func(name, script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	write("flock", "GORACE=atexit_sleep_ms=0 HOUSEPARTY_FLOCK_FIXTURE=1 "+shellquote.Quote(exe)+" -test.run='^TestGuardFlockFixture$' >/dev/null")
	write("sync", `[ "${GUARD_FIXTURE_SYNC:-ok}" = ok ] && [ "$1" = '-f' ] && [ -f "$2" ]`)
	write("date", `printf '2030-01-02T03:04:05.000000000Z\n'`)
	write("systemctl", `case "$*" in
		'show --property=ActiveState --value -- job.service') printf '%s\n' "${GUARD_FIXTURE_STATE:-failed}";;
		'--job-mode=fail restart -- job.service')
			printf 'effect\n' >>"$HOME/guard-effects"
			[ "${GUARD_FIXTURE_EFFECT:-ok}" = ok ];;
		*) exit 9;;
	esac`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func guardedBoxMark(t *testing.T, suffix string) string {
	t.Helper()
	dir := filepath.Join(os.Getenv("HOME"), ".houseparty", "deploys")
	if err := os.MkdirAll(dir, 0o700); err != nil {
		t.Fatal(err)
	}
	if suffix != "" {
		if err := os.WriteFile(filepath.Join(dir, "proj.prod.job.marker"), []byte("proj/prod/job rev1 "+suffix+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

func effects(t *testing.T) int {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), "guard-effects"))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return strings.Count(string(data), "effect\n")
}

func runRestartFixture(lock *boxLock, action string, status bool) (string, error) {
	out, err := output(lock.restart(action, status))
	if err != nil {
		err = restartError(err)
	}
	return out, err
}

func TestGuardedRestartDenials(t *testing.T) {
	for _, tc := range []struct {
		name, marker, state string
		code                int
	}{
		{"missing marker", "", "", exitWatchIncomplete},
		{"legacy marker", guardDeploy, "", exitWatchIncomplete},
		{"pending watch", guardDeploy + " pending:job.service", "", exitWatchIncomplete},
		{"changed unit", guardDeploy + " passed:other.service", "", exitWatchIncomplete},
		{"newer deploy", "bb11111111111111 passed:job.service", "", exitSuperseded},
		{"ambiguous marker", guardDeploy + " passed:job.service\nextra", "", exitWatchIncomplete},
		{"healthy systemd unit", guardDeploy + " passed:job.service", "active", exitBeforeFailed},
		{"unconfirmed systemd unit", guardDeploy + " passed:job.service", "unknown", exitBeforeFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			installRestartFixtures(t)
			guardedBoxMark(t, tc.marker)
			t.Setenv("GUARD_FIXTURE_STATE", tc.state)
			lock := &boxLock{key: "proj.prod.job", service: "proj/prod/job", deployID: guardDeploy, restartUnit: guardUnit}
			if _, err := runRestartFixture(lock, guardAction, false); err == nil || exitCode(err) != tc.code {
				t.Fatalf("got %v, want exit %d", err, tc.code)
			}
			if n := effects(t); n != 0 {
				t.Fatalf("%d effects in a refusal", n)
			}
		})
	}
}

func TestGuardedRestartRequiresCanonicalFlock(t *testing.T) {
	lock := &boxLock{key: "proj.prod.job", service: "proj/prod/job", deployID: guardDeploy, restartUnit: guardUnit}
	t.Setenv("HOME", t.TempDir())
	dir := guardedBoxMark(t, guardDeploy+" passed:job.service")
	path := t.TempDir()
	mkdir, err := exec.LookPath("mkdir")
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(mkdir, filepath.Join(path, "mkdir")); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("/bin/sh", "-c", lock.restart(guardAction, false)[2])
	c.Env = append(os.Environ(), "PATH="+path)
	if err := c.Run(); err == nil || exitCode(restartError(err)) != exitLockUnavailable {
		t.Fatalf("missing flock: %v", err)
	}

	installRestartFixtures(t)
	file, err := os.OpenFile(filepath.Join(dir, "proj.prod.job.lock"), os.O_CREATE|os.O_WRONLY, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	if _, err := runRestartFixture(lock, guardAction, false); err == nil || exitCode(err) != exitLockTimeout {
		t.Fatalf("contended canonical flock: %v", err)
	}
	if n := effects(t); n != 0 {
		t.Fatalf("%d effects without the canonical lock", n)
	}
}

func TestGuardedRestartReceiptsFenceReplay(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	installRestartFixtures(t)
	guardedBoxMark(t, guardDeploy+" passed:job.service")
	lock := &boxLock{key: "proj.prod.job", service: "proj/prod/job", deployID: guardDeploy, restartUnit: guardUnit}
	if out, err := runRestartFixture(lock, guardAction, true); err != nil || out != "not_applied\n" {
		t.Fatalf("unstarted status = %q, %v", out, err)
	}
	got, err := runRestartFixture(lock, guardAction, false)
	if err != nil || !strings.HasPrefix(got, "applied ") {
		t.Fatalf("applied = %q, %v", got, err)
	}
	guardedBoxMark(t, "bb11111111111111 passed:job.service")
	for _, lookup := range []bool{true, false} {
		if out, err := runRestartFixture(lock, guardAction, lookup); err != nil || out != got {
			t.Fatalf("status=%t: got %q, %v want %q", lookup, out, err, got)
		}
	}
	newer := *lock
	newer.deployID = "bb11111111111111"
	if _, err := runRestartFixture(&newer, guardAction, false); err == nil || exitCode(err) != exitReceiptUnknown {
		t.Fatalf("rebound action = %v", err)
	}
	t.Setenv("GUARD_FIXTURE_EFFECT", "lost")
	for _, status := range []bool{false, true, false} {
		if _, err := runRestartFixture(&newer, "operator:43/1", status); err == nil || exitCode(err) != exitReceiptUnknown {
			t.Fatalf("ambiguous effect, status=%t = %v", status, err)
		}
	}
	t.Setenv("GUARD_FIXTURE_SYNC", "fail")
	if _, err := runRestartFixture(&newer, "operator:44/1", false); err == nil || exitCode(err) != exitReceiptUnknown {
		t.Fatalf("unavailable durable intent = %v", err)
	}
	if n := effects(t); n != 2 {
		t.Fatalf("observed %d effects, want one per started action", n)
	}
}

func TestGuardedRestartScope(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*registry.Machine, *registry.Service, guardedRestarts)
	}{
		{"production machine", func(m *registry.Machine, _ *registry.Service, _ guardedRestarts) { m.Class = "production" }},
		{"changed host", func(_ *registry.Machine, s *registry.Service, _ guardedRestarts) { s.Host = "other-box" }},
		{"changed SSH account", func(_ *registry.Machine, s *registry.Service, _ guardedRestarts) { s.User = "other-user" }},
		{"suspended service", func(_ *registry.Machine, s *registry.Service, _ guardedRestarts) { s.Status = registry.StatusSuspended }},
		{"different deploy method", func(_ *registry.Machine, s *registry.Service, _ guardedRestarts) { s.Deploy.Method = "script" }},
		{"duplicate unit", func(_ *registry.Machine, _ *registry.Service, r guardedRestarts) {
			r["proj/prod/other"] = r["proj/prod/job"]
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m := &registry.Machine{Name: "box", Class: "internal"}
			s := &registry.Service{Name: "job", Machine: "box", Host: "box", User: "deploy", Connect: registry.ConnectSSH, Deploy: &registry.Deploy{Method: "files"}}
			env := &registry.Env{Project: "proj", Env: "prod", Machines: []*registry.Machine{m}, Services: []*registry.Service{s}}
			reg := &registry.Registry{Envs: []*registry.Env{env}}
			restarts := guardedRestarts{"proj/prod/job": {Machine: "box", User: "deploy", Unit: guardUnit}}
			tc.change(m, s, restarts)
			if unit := restarts.unit(reg, env, s); unit != "" {
				t.Fatalf("restart offered for %s", unit)
			}
		})
	}
}

func TestGuardedWatchCompletionChecksCurrentAttempt(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	installRestartFixtures(t)
	dir := guardedBoxMark(t, "bb11111111111111 pending:job.service")
	lock := &boxLock{key: "proj.prod.job", service: "proj/prod/job", deployID: guardDeploy, restartUnit: guardUnit}
	if _, err := output(lock.completeWatch(nil)); !isSuperseded(err) {
		t.Fatalf("old watch changed a newer marker: %v", err)
	}
	marker, err := os.ReadFile(filepath.Join(dir, "proj.prod.job.marker"))
	if err != nil || !strings.HasSuffix(string(marker), "bb11111111111111 pending:job.service\n") {
		t.Fatalf("new marker = %q, %v", marker, err)
	}
}

func TestGuardedWatchDoesNotPublishSuccessWhenFinalizationRefuses(t *testing.T) {
	f := newWatchFixture(t)
	installRestartFixtures(t)
	dir := guardedBoxMark(t, "bb11111111111111 pending:job.service")
	reg, err := f.ctx.Registry()
	if err != nil {
		t.Fatal(err)
	}
	svc := reg.Envs[0].Services[0]
	lock := newBoxLock(reg.Envs[0], svc, guardDeploy)
	lock.restartUnit = guardUnit
	rec := history.Record{ID: guardDeploy, Project: "proj", Env: "prod", Service: "job", Watch: &history.Watch{State: history.WatchWatching}}
	var published history.Record
	f.ctx.PublishDeploy = func(r history.Record) error {
		published = r
		return nil
	}
	w := &watched{svc: svc, rec: rec, lock: lock, done: true, result: history.ResultPassed, healthy: true}
	f.ctx.finishWatch(w, watchOpts{notify: []string{"agent:author"}}, time.Second)
	marker, err := os.ReadFile(filepath.Join(dir, "proj.prod.job.marker"))
	if err != nil || !strings.HasSuffix(string(marker), "bb11111111111111 pending:job.service\n") {
		t.Fatalf("newer marker modified: %q, %v", marker, err)
	}
	if w.result != history.ResultInconclusive || published.Watch == nil || published.Watch.Result != history.ResultInconclusive ||
		len(f.sent) != 1 || f.sent[0].Result != history.ResultInconclusive || len(f.shipped) != 0 {
		t.Fatalf("superseded watch published success: %s, %+v, %+v, %+v", w.result, published.Watch, f.sent, f.shipped)
	}
}

func TestGuardedRestartCLIRequiresProtectedScopeAndCompletedWatch(t *testing.T) {
	f := newWatchFixture(t)
	installRestartFixtures(t)
	f.setManifest(t, "services:", "machines:\n  - {name: box, class: internal, provider: physical}\nservices:")
	f.setManifest(t, "    host: box", "    host: box\n    machine: box")
	args := []string{"proj", "prod", "job", guardDeploy, guardAction}
	if err := runRestartService(f.ctx, args); err == nil || !strings.Contains(err.Error(), "review policy") {
		t.Fatalf("unreviewed target allowed: %v", err)
	}
	ops := filepath.Join(f.ctx.Cfg.RegistryPath, "ops")
	if err := os.Mkdir(ops, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ops, "review-policy.yaml"), []byte(
		"guarded_restarts:\n  proj/prod/job: {machine: box, user: me, unit: job.service}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := runRestartService(f.ctx, []string{"proj", "pro", "job", guardDeploy, guardAction}); err == nil || !strings.Contains(err.Error(), "exact") {
		t.Fatalf("shorthand target allowed: %v", err)
	}
	if err := runRestartService(f.ctx, []string{"proj", "prod", "job", guardDeploy, "operator:42/02"}); err == nil {
		t.Fatal("noncanonical action ID allowed")
	}
	checked := false
	var attempt string
	f.ctx.WatchProbe = func(svc *registry.Service) error {
		if !checked {
			checked = true
			reg, _ := f.ctx.Registry()
			lock := newBoxLock(reg.Envs[0], svc, "")
			attempt = f.ctx.readMarker(svc, lock)
			if err := runRestartService(f.ctx, []string{"proj", "prod", "job", attempt, guardAction}); err == nil || exitCode(err) != exitWatchIncomplete {
				t.Fatalf("active watch allowed: %v", err)
			}
		}
		return nil
	}
	if err := f.deploy(t, "--watch=250ms"); err != nil {
		t.Fatal(err)
	}
	if !expectedDeployID.MatchString(attempt) {
		t.Fatalf("could not read the deploy attempt: %q", attempt)
	}
	f.ctx.JSON = true
	guardArgs := []string{"proj", "prod", "job", attempt, guardAction, "--guard", "--expect-unit", "wrong.service"}
	if err := runRestartService(f.ctx, guardArgs); err == nil || !strings.Contains(err.Error(), "expected unit differs") {
		t.Fatalf("unexpected unit allowed: %v", err)
	}
	if _, err := exec.LookPath("timeout"); err == nil {
		f.out.Reset()
		f.ctx.Err = io.Discard
		f.ctx.In = strings.NewReader("check\nstatus\ncheck\nrelease\n")
		guardArgs[7] = guardUnit
		if err := runRestartService(f.ctx, guardArgs); err != nil {
			t.Fatalf("guard refused completed watch: %v", err)
		}
		read := json.NewDecoder(strings.NewReader(f.out.String()))
		binding := restartReceipt{ActionID: guardAction, Service: "proj/prod/job", ExpectedDeployID: attempt, Unit: guardUnit}
		for _, state := range []string{"ready", "ready", "not_applied", "ready"} {
			guardTestReply(t, read, binding, state)
		}
		if n := effects(t); n != 0 {
			t.Fatalf("status had %d effects", n)
		}
	}
	f.out.Reset()
	if err := runRestartService(f.ctx, []string{"proj", "prod", "job", attempt, guardAction}); err != nil {
		t.Fatalf("completed watch refused: %v", err)
	}
	var r restartReceipt
	if err := json.Unmarshal(f.out.Bytes(), &r); err != nil || r.State != "applied" || r.ActionID != guardAction ||
		r.ExpectedDeployID != attempt || r.Unit != guardUnit || r.AppliedAt == nil || effects(t) != 1 {
		t.Fatalf("unexpected receipt %q: %v", f.out, err)
	}
}
