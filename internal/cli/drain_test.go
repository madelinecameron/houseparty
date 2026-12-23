package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/metrics"
	"github.com/madelinecameron/houseparty/internal/registry"
)

// installDrainFixtures adds, after installRestartFixtures, a drain, ready
// and resume command, a systemctl whose unit state is the file unit-state in
// HOME, and a clock: sleep adds to HOME/clock at once and date +%s reads it.
//
//	DRAIN_RC     drain's exit status (default 1 while busy)
//	READY_AFTER  how many ready answers say false first (default 0)
//	READY_BODY   the answer once ready (default {"ready": true, "running": 0})
//	EXIT_ON_DRAIN=1  the unit stops by itself when drained
func installDrainFixtures(t *testing.T) {
	t.Helper()
	installRestartFixtures(t)
	dir := t.TempDir()
	write := func(name, script string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(dir, name), []byte("#!/bin/sh\n"+script), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	write("drainfx", `printf 'drain\n' >>"$HOME/drain-calls"
		[ "${EXIT_ON_DRAIN:-0}" = 1 ] && printf 'inactive\n' >"$HOME/unit-state"
		exit "${DRAIN_RC:-1}"`)
	write("readyfx", `ready='{"ready": true, "running": 0}'
		n=$(cat "$HOME/ready-n" 2>/dev/null || echo 0); n=$((n + 1)); echo "$n" >"$HOME/ready-n"
		if [ "$n" -gt "${READY_AFTER:-0}" ]; then printf '%s\n' "${READY_BODY:-$ready}"
		else echo '{"ready": false, "running": 1, "detail": "task 7"}'; fi`)
	write("resumefx", `printf 'resume\n' >>"$HOME/drain-calls"`)
	write("sleep", `c=$(cat "$HOME/clock" 2>/dev/null || echo 1000); echo $((c + $1)) >"$HOME/clock"`)
	write("date", `if [ "$1" = +%s ]; then cat "$HOME/clock" 2>/dev/null || echo 1000; else printf '2030-01-02T03:04:05.000000000Z\n'; fi`)
	write("systemctl", `case "$*" in
		'show --property=ActiveState --value -- job.service') cat "$HOME/unit-state" 2>/dev/null || echo active;;
		'--job-mode=fail restart -- job.service')
			printf 'effect\n' >>"$HOME/guard-effects"
			[ "${GUARD_FIXTURE_EFFECT:-ok}" = ok ];;
		*) exit 9;;
	esac`)
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

func drainFixture(deferOnTimeout bool) *drainStep {
	return &drainStep{
		ref: registry.Ref{Project: "proj", Env: "prod", Service: "job"},
		restart: &registry.Restart{Drain: &registry.Probe{Cmd: "drainfx"}, Ready: &registry.Probe{Cmd: "readyfx"},
			Resume: &registry.Probe{Cmd: "resumefx"}, Wait: "10s"},
		target:         restartTarget{unit: guardUnit},
		deferOnTimeout: deferOnTimeout,
	}
}

func homeFile(t *testing.T, name string) string {
	t.Helper()
	data, err := os.ReadFile(filepath.Join(os.Getenv("HOME"), name))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(data)
}

// runDrainedDeploy runs a deploy's locked shell on this machine, with an
// inner deploy that records an effect and exits innerRC.
func runDrainedDeploy(t *testing.T, d *drainStep, innerRC string) (*drainLog, error) {
	t.Helper()
	lock := &boxLock{key: "proj.prod.job", service: "proj/prod/job", deployID: guardDeploy, drain: d}
	inner := `printf 'effect\n' >>"$HOME/guard-effects"; exit ` + innerRC
	log := &drainLog{w: &bytes.Buffer{}}
	_, err := outputTo(lockedShell([]string{"sh", "-c", inner}, lock), log)
	return log, err
}

func TestDrainBeforeDeploy(t *testing.T) {
	for _, tc := range []struct {
		name, readyAfter, readyBody, drainRC, exitOnDrain, state string
		force                                                    bool
		result                                                   string
		waited, effects                                          int
		deferred, resumed, drained                               bool
	}{
		{name: "ready at once", result: "ready", effects: 1, resumed: true, drained: true},
		{name: "ready after a wait", readyAfter: "2", result: "ready", waited: 10, effects: 1, resumed: true, drained: true},
		{name: "exits by itself", readyAfter: "99", exitOnDrain: "1", result: "exited", effects: 1, resumed: true, drained: true},
		{name: "already crashed", state: "failed", result: "exited", effects: 1},
		{name: "never ready", readyAfter: "99", result: "timeout", waited: 10, deferred: true, resumed: true, drained: true},
		{name: "never ready with --force", readyAfter: "99", force: true, result: "timeout", waited: 10, effects: 1, resumed: true, drained: true},
		{name: "nested ready is not ready", readyBody: `{"ready": false, "previous": {"ready": true}}`, result: "timeout", waited: 10, deferred: true, resumed: true, drained: true},
		{name: "nested ready on its own line is not ready", readyBody: "{\"ready\": false, \"previous\":\n{\"ready\": true}}", result: "timeout", waited: 10, deferred: true, resumed: true, drained: true},
		{name: "pretty-printed ready", readyBody: "{\n  \"ready\": true,\n  \"running\": 0\n}", result: "ready", effects: 1, resumed: true, drained: true},
		{name: "no answer", drainRC: "124", readyAfter: "99", result: "no_answer", effects: 1, resumed: true, drained: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			installDrainFixtures(t)
			guardedBoxMark(t, "")
			t.Setenv("READY_AFTER", tc.readyAfter)
			if tc.readyBody != "" {
				t.Setenv("READY_BODY", tc.readyBody)
			}
			t.Setenv("DRAIN_RC", tc.drainRC)
			t.Setenv("EXIT_ON_DRAIN", tc.exitOnDrain)
			if tc.state != "" {
				if err := os.WriteFile(filepath.Join(os.Getenv("HOME"), "unit-state"), []byte(tc.state+"\n"), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			d := drainFixture(!tc.force)
			log, err := runDrainedDeploy(t, d, "0")
			if drainDeferred(err, d, log) != tc.deferred || (!tc.deferred && err != nil) {
				t.Fatalf("err = %v, deferred want %v", err, tc.deferred)
			}
			if log.result != tc.result || log.waited != tc.waited {
				t.Errorf("drain %s after %ds, want %s after %ds", log.result, log.waited, tc.result, tc.waited)
			}
			if n := effects(t); n != tc.effects {
				t.Errorf("%d deploys ran, want %d", n, tc.effects)
			}
			calls := homeFile(t, "drain-calls")
			if strings.Contains(calls, "resume") != tc.resumed || strings.Contains(calls, "drain") != tc.drained {
				t.Errorf("calls %q, want resumed %v drained %v", calls, tc.resumed, tc.drained)
			}
			if tc.result == "no_answer" && homeFile(t, "ready-n") != "" {
				t.Error("a service that did not answer drain was waited for")
			}
			marker := homeFile(t, ".houseparty/deploys/proj.prod.job.marker")
			if tc.deferred == (marker != "") {
				t.Errorf("marker %q after a deploy deferred=%v", marker, tc.deferred)
			}
		})
	}
}

func TestDrainResumesAfterAFailedDeploy(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	installDrainFixtures(t)
	guardedBoxMark(t, "")
	d := drainFixture(true)
	if log, err := runDrainedDeploy(t, d, "3"); exitCode(restartError(err)) == 0 || drainDeferred(err, d, log) {
		t.Fatalf("err = %v, want the deploy's failure", err)
	}
	if !strings.Contains(homeFile(t, "drain-calls"), "resume") {
		t.Error("a failed deploy left the service drained")
	}
}

func TestDrainBeforeRepair(t *testing.T) {
	check, err := unhealthyCheck(&registry.Health{Cmd: "probe"}, "cmd")
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name, readyAfter, effect, result string
		applied, resumed                 bool
	}{
		{"ready after a wait", "1", "ok", "ready", true, false},
		{"never ready restarts anyway", "99", "ok", "timeout", true, false},
		{"cancelled restart resumes", "0", "fail", "ready", false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HOME", t.TempDir())
			installDrainFixtures(t)
			guardedBoxMark(t, guardDeploy+" passed:"+guardUnit)
			t.Setenv("READY_AFTER", tc.readyAfter)
			t.Setenv("GUARD_FIXTURE_EFFECT", tc.effect)
			lock := &boxLock{key: "proj.prod.job", service: "proj/prod/job", deployID: guardDeploy,
				restartUnit: guardUnit, restartCheck: check, drain: drainFixture(false)}
			log := &drainLog{w: &bytes.Buffer{}}
			out, err := outputTo(lock.restart(guardAction, false), log)
			if applied := err == nil && strings.HasPrefix(out, "applied "); applied != tc.applied {
				t.Fatalf("got %q, %v; want applied %v", out, err, tc.applied)
			}
			if log.result != tc.result {
				t.Errorf("drain %s, want %s", log.result, tc.result)
			}
			if got := strings.Contains(homeFile(t, "drain-calls"), "resume"); got != tc.resumed {
				t.Errorf("resumed %v, want %v", got, tc.resumed)
			}
		})
	}
}

const drainManifest = `project: proj
env: prod
services:
  - name: job
    role: worker
    connect: ssh
    host: box
    deploy:
      method: compose
      path: /srv/proj
      service: job
    restart:
      drain: {cmd: drainfx}
      ready: {cmd: readyfx}
      resume: {cmd: resumefx}
      wait: 10s
`

// An inner deploy that itself exits 83 is a failed deploy, not a deferred one.
func TestDeployExit83IsNotADeferral(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	installDrainFixtures(t)
	guardedBoxMark(t, "")
	d := drainFixture(true)
	log, err := runDrainedDeploy(t, d, "83")
	if log.result != "ready" || drainDeferred(err, d, log) {
		t.Fatalf("drain %s, err %v reported as deferred", log.result, err)
	}
	if drainDeferred(err, nil, nil) {
		t.Error("exit 83 without a drain reported as deferred")
	}
}

// A deploy that gives up waiting exits ExitDeferred, records its drain and
// changes nothing on the box.
func TestDeployDefersWhileWorkRuns(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("HOUSEPARTY_HOME", t.TempDir())
	installDrainFixtures(t)
	t.Setenv("READY_AFTER", "99")
	ssh := t.TempDir()
	if err := os.WriteFile(filepath.Join(ssh, "ssh"), []byte("#!/bin/sh\nfor a; do last=$a; done\nexec sh -c \"$last\"\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", ssh+string(os.PathListSeparator)+os.Getenv("PATH"))
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "prod.yaml"), []byte(drainManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	var out, stderr bytes.Buffer
	var drains []metrics.Drain
	ctx := &Context{Cfg: &config.Config{RegistryPath: root}, Out: &out, Err: &stderr,
		Now:       func() time.Time { return time.Unix(1700000000, 0) },
		PushDrain: func(d metrics.Drain) error { drains = append(drains, d); return nil }}
	err := runDeploy(ctx, []string{"proj", "prod", "job"})
	if exitCode(err) != ExitDeferred || !strings.Contains(err.Error(), "--force") {
		t.Fatalf("err = %v\n%s", err, stderr.String())
	}
	if len(drains) != 1 || drains[0].Result != "timeout" || drains[0].Waited != 10*time.Second || drains[0].Service != "job" {
		t.Errorf("drains = %+v", drains)
	}
	if !strings.Contains(stderr.String(), "task 7") {
		t.Errorf("the wait did not show what the service runs:\n%s", stderr.String())
	}
	if !strings.Contains(homeFile(t, "drain-calls"), "resume") || homeFile(t, ".houseparty/deploys/proj.prod.job.marker") != "" {
		t.Errorf("a deferred deploy changed the box: calls %q", homeFile(t, "drain-calls"))
	}
}

func TestDeployDryRunNamesTheDrain(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "prod.yaml"), []byte(drainManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	ctx := &Context{Cfg: &config.Config{RegistryPath: root}, Out: &out, Err: &out, DryRun: true}
	if err := runDeploy(ctx, []string{"proj", "prod", "job", "--force"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "waits up to 10s") || !strings.Contains(out.String(), "deploys anyway") {
		t.Errorf("dry run:\n%s", out.String())
	}
}

func TestDrainLogKeepsTheResultLine(t *testing.T) {
	var out bytes.Buffer
	l := &drainLog{w: &out}
	for _, chunk := range []string{"houseparty: waiting for p/e/s: {}\nhouseparty: dr", "ain ready 15\nrest"} {
		if _, err := l.Write([]byte(chunk)); err != nil {
			t.Fatal(err)
		}
	}
	if l.result != "ready" || l.waited != 15 || !strings.HasSuffix(out.String(), "rest") {
		t.Errorf("result %q waited %d out %q", l.result, l.waited, out.String())
	}
}
