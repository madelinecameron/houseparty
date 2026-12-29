package cli

import (
	"encoding/json"
	"errors"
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
	write("docker", `case "$*" in
		'compose ps -a -q web') printf 'cid1\n';;
		'inspect -f {{.State.Status}} cid1') printf '%s\n' "${GUARD_FIXTURE_CONTAINER:-exited}";;
		'compose restart web')
			printf 'effect\n' >>"$HOME/guard-effects"
			[ "${GUARD_FIXTURE_EFFECT:-ok}" = ok ];;
		*) exit 9;;
	esac`)
	write("probe", `[ "${GUARD_FIXTURE_HEALTH:-fail}" = ok ]`)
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

// restartScopeFixture is a files service on an internal machine, with no
// guarded_restarts entry, plus the infra machines that are never restarted.
func restartScopeFixture() (*registry.Registry, *registry.Env, *registry.Service, *restartPolicy) {
	m := &registry.Machine{Name: "box", Class: "internal"}
	s := &registry.Service{Name: "job", Machine: "box", Host: "box", User: "deploy", Connect: registry.ConnectSSH,
		Source: &registry.Source{Repo: "https://github.com/o/job"}, Logs: &registry.Logs{Unit: guardUnit},
		Deploy: &registry.Deploy{Method: "files"}}
	env := &registry.Env{Project: "proj", Env: "prod", Machines: []*registry.Machine{m}, Services: []*registry.Service{s,
		{Name: "machine", Role: registry.RoleMachine, Machine: "box", Host: "100.64.0.7"},
		{Name: "machine2", Role: registry.RoleMachine, Machine: "box2", Host: "100.64.0.8"}}}
	infra := &registry.Env{Project: "infra", Env: "prod", Machines: []*registry.Machine{
		{Name: "vault", Class: "internal"}, {Name: "proxmox", Class: "internal"}}}
	reg := &registry.Registry{Envs: []*registry.Env{env, infra}}
	return reg, env, s, &restartPolicy{}
}

func TestRestartScopeAllowsServicesOnActiveRegisteredMachines(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*registry.Service, *restartPolicy)
		want   restartTarget
	}{
		{"files unit from logs.unit", func(*registry.Service, *restartPolicy) {}, restartTarget{unit: guardUnit}},
		{"override unit", func(_ *registry.Service, p *restartPolicy) {
			p.Restarts = map[string]guardedRestart{"proj/prod/job": {Machine: "box", User: "deploy", Unit: "other.service"}}
		}, restartTarget{unit: "other.service"}},
		{"compose service", func(s *registry.Service, _ *restartPolicy) {
			s.Logs, s.Deploy = nil, &registry.Deploy{Method: "compose", Path: "/srv/app", Service: "web"}
		}, restartTarget{unit: "compose:web", dir: "/srv/app"}},
		{"host of the machine entry", func(s *registry.Service, _ *restartPolicy) { s.Host = "100.64.0.7" }, restartTarget{unit: guardUnit}},
		{"compose service with no source", func(s *registry.Service, _ *restartPolicy) {
			s.Source, s.Logs, s.Deploy = nil, nil, &registry.Deploy{Method: "compose", Path: "/srv/app", Service: "web"}
		}, restartTarget{unit: "compose:web", dir: "/srv/app"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg, env, s, p := restartScopeFixture()
			tc.change(s, p)
			if got := p.target(reg, env, s); got != tc.want {
				t.Fatalf("target = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestRestartScopeNeedsNoReviewPolicy(t *testing.T) {
	reg, env, s, _ := restartScopeFixture()
	var p *restartPolicy
	if got := p.target(reg, env, s); got.unit != guardUnit {
		t.Fatalf("target = %+v without a review policy", got)
	}
}

func TestRestartScopeRefusals(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*registry.Registry, *registry.Service, *restartPolicy)
	}{
		{"Vault by machine", func(_ *registry.Registry, s *registry.Service, _ *restartPolicy) {
			s.Machine, s.Host = "vault", "vault"
		}},
		{"Vault by host", func(_ *registry.Registry, s *registry.Service, _ *restartPolicy) { s.Host = "vault" }},
		{"Proxmox host", func(_ *registry.Registry, s *registry.Service, _ *restartPolicy) {
			s.Machine, s.Host = "proxmox", "proxmox"
		}},
		{"unregistered machine", func(_ *registry.Registry, s *registry.Service, _ *restartPolicy) {
			s.Machine, s.Host = "unknown-box", "unknown-box"
		}},
		{"suspended machine", func(r *registry.Registry, _ *registry.Service, _ *restartPolicy) {
			r.Envs[0].Machines[0].Status = registry.StatusSuspended
		}},
		{"retired machine", func(r *registry.Registry, _ *registry.Service, _ *restartPolicy) {
			r.Envs[0].Machines[0].Status = registry.StatusRetired
		}},
		{"restart never", func(_ *registry.Registry, s *registry.Service, _ *restartPolicy) {
			s.Restart = &registry.Restart{Never: true}
		}},
		{"changed host", func(_ *registry.Registry, s *registry.Service, _ *restartPolicy) { s.Host = "other-box" }},
		{"host of another machine", func(_ *registry.Registry, s *registry.Service, _ *restartPolicy) { s.Host = "100.64.0.8" }},
		{"suspended service", func(_ *registry.Registry, s *registry.Service, _ *restartPolicy) { s.Status = registry.StatusSuspended }},
		{"script deploy", func(_ *registry.Registry, s *registry.Service, _ *restartPolicy) { s.Deploy.Method = "script" }},
		{"files deploy without a unit", func(_ *registry.Registry, s *registry.Service, _ *restartPolicy) { s.Logs = nil }},
		{"whole compose stack", func(_ *registry.Registry, s *registry.Service, _ *restartPolicy) {
			s.Deploy = &registry.Deploy{Method: "compose", Path: "/srv/app"}
		}},
		{"override for another account", func(_ *registry.Registry, _ *registry.Service, p *restartPolicy) {
			p.Restarts = map[string]guardedRestart{"proj/prod/job": {Machine: "box", User: "other", Unit: guardUnit}}
		}},
		{"duplicate unit", func(r *registry.Registry, s *registry.Service, _ *restartPolicy) {
			other := *s
			other.Name = "other"
			r.Envs[0].Services = append(r.Envs[0].Services, &other)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			reg, env, s, p := restartScopeFixture()
			tc.change(reg, s, p)
			if got := p.target(reg, env, s); got.unit != "" {
				t.Fatalf("restart offered for %+v", got)
			}
		})
	}
}

func TestRestartActsOnHungUnitsAndUnhealthyContainers(t *testing.T) {
	check, err := unhealthyCheck(&registry.Health{Cmd: "probe"}, "cmd")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, state, container, health string
		target                         restartTarget
		check                          string
		code                           int
	}{
		{"hung systemd unit", "active", "", "fail", restartTarget{unit: guardUnit}, check, 0},
		{"healthy systemd unit", "active", "", "ok", restartTarget{unit: guardUnit}, check, exitBeforeFailed},
		{"exited container", "", "exited", "", restartTarget{unit: "compose:web"}, "", 0},
		{"unhealthy container", "", "running", "fail", restartTarget{unit: "compose:web"}, check, 0},
		{"healthy container", "", "running", "ok", restartTarget{unit: "compose:web"}, check, exitBeforeFailed},
		{"running container without a check", "", "running", "", restartTarget{unit: "compose:web"}, "", exitBeforeFailed},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			installRestartFixtures(t)
			guardedBoxMark(t, guardDeploy+" passed:"+tc.target.unit)
			t.Setenv("GUARD_FIXTURE_STATE", tc.state)
			t.Setenv("GUARD_FIXTURE_CONTAINER", tc.container)
			t.Setenv("GUARD_FIXTURE_HEALTH", tc.health)
			if strings.HasPrefix(tc.target.unit, "compose:") {
				tc.target.dir = t.TempDir()
			}
			lock := &boxLock{key: "proj.prod.job", service: "proj/prod/job", deployID: guardDeploy, restartCheck: tc.check}
			lock.setRestart(tc.target)
			out, err := runRestartFixture(lock, guardAction, false)
			if tc.code != 0 {
				if exitCode(err) != tc.code || effects(t) != 0 {
					t.Fatalf("got %v with %d effects, want exit %d", err, effects(t), tc.code)
				}
				return
			}
			if err != nil || !strings.HasPrefix(out, "applied ") || effects(t) != 1 {
				t.Fatalf("got %q, %v with %d effects", out, err, effects(t))
			}
		})
	}
}

func TestUnhealthyCheckMustBeDeclared(t *testing.T) {
	if _, err := unhealthyCheck(&registry.Health{Cmd: "probe"}, "http"); err == nil {
		t.Fatal("undeclared http check accepted")
	}
	if _, err := unhealthyCheck(nil, "cmd"); err == nil {
		t.Fatal("missing health accepted")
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

// allowRestarts puts the fixture's job on an internal machine, with its unit
// in logs.unit and no guarded_restarts entry.
func allowRestarts(t *testing.T, f *watchFixture) {
	t.Helper()
	f.setManifest(t, "services:", "machines:\n  - {name: box, class: internal, provider: physical}\nservices:")
	f.setManifest(t, "    host: box", "    host: box\n    machine: box\n    logs: {unit: job.service}")
	f.setManifest(t, "      repo: "+f.repo, "      repo: https://github.com/o/job")
}

func TestGuardedRestartCLIRequiresProtectedScopeAndCompletedWatch(t *testing.T) {
	f := newWatchFixture(t)
	installRestartFixtures(t)
	allowRestarts(t, f)
	f.setManifest(t, "provider: physical}", "provider: physical, status: retired, status_reason: gone}")
	args := []string{"proj", "prod", "job", guardDeploy, guardAction}
	if err := runRestartService(f.ctx, args); exitCode(err) != exitNotGuarded {
		t.Fatalf("retired machine allowed: %v", err)
	}
	f.setManifest(t, ", status: retired, status_reason: gone}", "}")
	if err := runRestartService(f.ctx, append(args, "--unhealthy", "http")); err == nil || !strings.Contains(err.Error(), "no http health check") {
		t.Fatalf("undeclared check allowed: %v", err)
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

func TestRestartOnBoxRunsWithoutSSHOnTheServiceMachineOnly(t *testing.T) {
	here, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct{ name, machine, refusal string }{
		{"the service's machine", here, ""},
		{"incomplete registry", here, "broken.yaml"},
		{"another machine", "other-box", "runs on other-box"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWatchFixture(t)
			installRestartFixtures(t)
			allowRestarts(t, f)
			f.setManifest(t, "{name: box, class: internal", "{name: "+tc.machine+", class: internal")
			f.setManifest(t, "    host: box\n    machine: box", "    host: "+tc.machine+"\n    machine: "+tc.machine)
			if tc.name == "incomplete registry" {
				fixtureWrite(t, filepath.Join(f.ctx.Cfg.RegistryPath, "broken.yaml"), "project: broken\nenv: dev\n")
			}
			t.Setenv("HOME", t.TempDir())
			guardedBoxMark(t, "")
			marker := filepath.Join(os.Getenv("HOME"), ".houseparty", "deploys", "proj.prod.job.marker")
			fixtureWrite(t, marker, "proj/prod/job rev1 "+guardDeploy+" passed:job.service\n")
			ssh := filepath.Join(t.TempDir(), "ssh")
			if err := os.WriteFile(ssh, []byte("#!/bin/sh\nexit 97\n"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", filepath.Dir(ssh)+string(os.PathListSeparator)+os.Getenv("PATH"))
			f.ctx.Err = io.Discard
			err := runRestartService(f.ctx, []string{"proj", "prod", "job", guardDeploy, guardAction, "--on-box"})
			if tc.refusal != "" {
				if err == nil || !strings.Contains(err.Error(), tc.refusal) || effects(t) != 0 {
					t.Fatalf("got %v with %d effects, want a refusal", err, effects(t))
				}
				return
			}
			if err != nil || effects(t) != 1 {
				t.Fatalf("got %v with %d effects, want one restart", err, effects(t))
			}
		})
	}
}

// A service of a live repo on a production machine restarts only when its
// health check fails, and exits 87 without a change when it passes.
func TestRestartOnProductionRefusesAHealthyService(t *testing.T) {
	for _, tc := range []struct {
		name, health string
		flags        []string
		code, effect int
	}{
		{"failed unit, failing check", "fail", nil, 0, 1},
		{"failed unit, passing check", "ok", nil, exitStillHealthy, 0},
		{"unhealthy, failing check", "fail", []string{"--unhealthy", "cmd"}, 0, 1},
		{"unhealthy, passing check", "ok", []string{"--unhealthy", "cmd"}, exitStillHealthy, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			f := newWatchFixture(t)
			installRestartFixtures(t)
			allowRestarts(t, f)
			f.setManifest(t, "class: internal", "class: production")
			f.setManifest(t, "      repo: https://github.com/o/job", "      repo: https://github.com/o/live")
			f.setManifest(t, "      cmd: grep -q good "+f.dest+"/state.txt", "      cmd: probe")
			ops := filepath.Join(f.ctx.Cfg.RegistryPath, "ops")
			if err := os.MkdirAll(ops, 0o700); err != nil {
				t.Fatal(err)
			}
			fixtureWrite(t, filepath.Join(ops, "review-policy.yaml"), "repos:\n  o/live: {stage: live}\n")
			guardedBoxMark(t, guardDeploy+" passed:job.service")
			t.Setenv("GUARD_FIXTURE_HEALTH", tc.health)
			f.ctx.Err = io.Discard
			err := runRestartService(f.ctx, append([]string{"proj", "prod", "job", guardDeploy, guardAction}, tc.flags...))
			if (tc.code == 0) != (err == nil) || (err != nil && exitCode(err) != tc.code) || effects(t) != tc.effect {
				t.Fatalf("got %v with %d effects, want exit %d and %d", err, effects(t), tc.code, tc.effect)
			}
		})
	}
}

func TestRestartOnProductionNeedsAHealthCheck(t *testing.T) {
	lock := &boxLock{production: true}
	if err := lock.setHealthChecks(nil, ""); err == nil {
		t.Fatal("a production service without a health check may be restarted")
	}
	internal := &boxLock{}
	if err := internal.setHealthChecks(nil, ""); err != nil || internal.healthyCheck != "" || internal.restartCheck != "" {
		t.Fatalf("an internal service changed: %v", err)
	}
}

// On a production machine the restart is refused only when every declared
// check passes, as the deploy watch judges health.
func TestRestartOnProductionNeedsEveryCheckToPass(t *testing.T) {
	for _, tc := range []struct {
		name, http, cmd string
		code            int
	}{
		{"http passes, cmd fails", "ok", "fail", 0},
		{"http fails, cmd passes", "fail", "ok", 0},
		{"both pass", "ok", "ok", exitStillHealthy},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			installRestartFixtures(t)
			curl := t.TempDir()
			fixtureWrite(t, filepath.Join(curl, "curl"), "#!/bin/sh\n[ \"$GUARD_FIXTURE_HTTP\" = ok ]\n")
			if err := os.Chmod(filepath.Join(curl, "curl"), 0o700); err != nil {
				t.Fatal(err)
			}
			t.Setenv("PATH", curl+string(os.PathListSeparator)+os.Getenv("PATH"))
			guardedBoxMark(t, guardDeploy+" passed:job.service")
			t.Setenv("GUARD_FIXTURE_HTTP", tc.http)
			t.Setenv("GUARD_FIXTURE_HEALTH", tc.cmd)
			lock := &boxLock{key: "proj.prod.job", service: "proj/prod/job", deployID: guardDeploy, restartUnit: guardUnit, production: true}
			if err := lock.setHealthChecks(&registry.Health{HTTP: "http://127.0.0.1:1/health", Cmd: "probe"}, ""); err != nil {
				t.Fatal(err)
			}
			restarts := 0
			if tc.code == 0 {
				restarts = 1
			}
			_, err := runRestartFixture(lock, guardAction, false)
			if (tc.code == 0) != (err == nil) || (err != nil && exitCode(err) != tc.code) || effects(t) != restarts {
				t.Fatalf("got %v with %d effects, want exit %d", err, effects(t), tc.code)
			}
		})
	}
}

// A box without the probe's tool confirmed nothing: exit 79, never 87.
func TestHealthCheckWithoutItsToolIsUnconfirmed(t *testing.T) {
	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, kind := range []string{"http", "tcp"} {
		check, err := healthCheck(&registry.Health{HTTP: "http://127.0.0.1:1/", TCP: "127.0.0.1:1"}, []string{kind}, exitStillHealthy)
		if err != nil {
			t.Fatal(err)
		}
		c := exec.Command(sh, "-c", check+"exit 0")
		c.Env = []string{"PATH=" + t.TempDir()}
		var ee *exec.ExitError
		if err := c.Run(); !errors.As(err, &ee) || ee.ExitCode() != exitBeforeFailed {
			t.Fatalf("%s without its tool: %v, want exit %d", kind, err, exitBeforeFailed)
		}
	}
}
