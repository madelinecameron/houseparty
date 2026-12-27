package reconcile

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/madelinecameron/houseparty/internal/providers"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/workplace-protocols/tailnet"
)

var t0 = time.Date(2030, 1, 7, 9, 0, 0, 0, time.UTC)

const (
	core      = "example-ops-prod-main"
	worker    = "example-queue-runner"
	record    = "weekly-backup@record.service"
	preflight = "weekly-backup@preflight.service"
	mondayTmr = "weekly-backup.timer"
	intakeSvc = "queue-intake.service"
	intakeTmr = "queue-intake.timer"
)

// cron is shaped like the registry's scheduled services: role cron, a machine,
// and a registered log unit.
func cron(name, machine, unit string) *registry.Service {
	return &registry.Service{Name: name, Role: registry.RoleCron, Connect: registry.ConnectSSH, Host: "198.51.100.12",
		Machine: machine, Logs: &registry.Logs{Unit: unit}}
}

// bundle is a service that packages the timer file but runs no schedule.
func bundle(name string) *registry.Service {
	return &registry.Service{Name: name, Role: registry.RoleApp, Connect: registry.ConnectSSH, Host: "198.51.100.13",
		Machine: worker, Deploy: &registry.Deploy{Method: "files", Paths: []string{"deploy/" + intakeTmr}}}
}

func opsEnv() *registry.Env {
	return &registry.Env{Project: "example-ops", Env: "prod", Services: []*registry.Service{cron("weekly-backup", core, record)}}
}

func operatorEnv() *registry.Env {
	guard := func(n, m string) *registry.Service {
		return &registry.Service{Name: n, Role: registry.RoleApp, Connect: registry.ConnectSSH, Host: "h", Machine: m, Logs: &registry.Logs{Unit: "service-repair-guard.service"}}
	}
	return &registry.Env{Project: "example-jobs", Env: "prod", Services: []*registry.Service{
		cron("intake", worker, intakeSvc),
		cron("service-review", worker, "service-review.service"),
		bundle("queue-reader"), bundle("queue-writer"), bundle("queue-monitor"),
		guard("repair-core", core), guard("repair-web", "example-ops-prod-web"),
	}}
}

func machinesEnv() *registry.Env {
	return &registry.Env{
		Project: "infra", Env: "prod",
		Machines: []*registry.Machine{
			{Name: "worker-1", Class: "internal", Provider: "proxmox", ProviderID: "9101"},
			{Name: "old-box", Class: "dev", Provider: "proxmox", ProviderID: "9102", Status: registry.StatusRetired, StatusReason: "replaced"},
			{Name: "gone", Class: "dev", Provider: "proxmox", ProviderID: "9103"},
			{Name: "rebuilt", Class: "dev", Provider: "proxmox", ProviderID: "9104"},
			{Name: "rented", Class: "dev", Provider: "hetzner", ProviderID: "9"},
		},
	}
}

func run(in Inputs, envs ...*registry.Env) *Report {
	return Run(envs, registry.Own(envs), in)
}

func provInputs() Inputs {
	return Inputs{
		Now:              t0,
		Resources:        []providers.Resource{{Provider: "proxmox", ID: "9101", Name: "worker-1", Status: "running"}, {Provider: "proxmox", ID: "9204", Name: "rebuilt", Status: "running"}},
		ProvidersChecked: []string{"proxmox"},
		Guests:           []Guest{{Provider: "proxmox", ID: "9101", Name: "worker-1"}},
	}
}

func obs(t *testing.T, rep *Report, kind, ref string) Observation {
	t.Helper()
	for _, o := range rep.Observations {
		if o.Kind == kind && o.Ref == ref {
			return o
		}
	}
	t.Fatalf("no %s observation %s in %+v", kind, ref, rep.Observations)
	return Observation{}
}

func hasGap(rep *Report, ref, reason string) bool {
	for _, g := range rep.CheckGaps {
		if g.Ref == ref && strings.Contains(g.Reason, reason) {
			return true
		}
	}
	return false
}

// tel is a telemetry fixture builder; every reading is stamped at.
type tel struct {
	at time.Time
	Telemetry
}

func newTel(at time.Time) *tel { return &tel{at: at} }

func (t *tel) unit(machine, unit, state string) *tel {
	t.Units = append(t.Units, UnitReading{Machine: machine, Unit: unit, State: state, At: t.at})
	return t
}
func (t *tel) installed(machine, unit string) *tel {
	t.Installed = append(t.Installed, UnitReading{Machine: machine, Unit: unit, At: t.at})
	return t
}
func (t *tel) timer(machine, timer, trigger string) *tel {
	t.Timers = append(t.Timers, TimerReading{Machine: machine, Timer: timer, Trigger: trigger, LastTrigger: t0.Add(-time.Hour), At: t.at})
	return t.installed(machine, timer).unit(machine, timer, "active")
}
func (t *tel) done() *Telemetry { c := t.Telemetry; return &c }

func mondayTel(at time.Time, trigger string) *tel {
	return newTel(at).unit(core, "ssh.service", "active").timer(core, mondayTmr, trigger).unit(core, preflight, "active")
}

func withTel(t *Telemetry) Inputs { return Inputs{Now: t0, Telemetry: t} }

func TestMachinesDistinguishRetiredMissingReplacedAndUnread(t *testing.T) {
	rep := run(provInputs(), machinesEnv())
	if o := obs(t, rep, "machine", "infra/prod/worker-1"); o.State != "present" || o.Availability != "available" || o.Freshness != "live" || o.ObservedAt != "2030-01-07T09:00:00Z" || o.Source != "proxmox" || o.Expected != "available" {
		t.Errorf("worker-1 = %+v", o)
	}
	// Retired: the registry decided it; the observation is still read and does not ask for attention.
	if o := obs(t, rep, "machine", "infra/prod/old-box"); o.Lifecycle != "retired" || o.Expected != "not_expected" || o.State != "missing" || o.Attention() {
		t.Errorf("old-box = %+v", o)
	}
	if o := obs(t, rep, "machine", "infra/prod/gone"); o.State != "missing" || o.Availability != "unavailable" || !o.Attention() {
		t.Errorf("gone = %+v", o)
	}
	if o := obs(t, rep, "machine", "infra/prod/rebuilt"); o.State != "replaced" || !strings.Contains(o.Detail, "9204") {
		t.Errorf("rebuilt = %+v", o)
	}
	if o := obs(t, rep, "machine", "infra/prod/rented"); o.State != "unknown" || o.Freshness != "unchecked" {
		t.Errorf("rented = %+v", o)
	}
	if !hasGap(rep, "infra/prod/rented", "provider inventory not read") || !hasGap(rep, "infra/prod/worker-1", "guest agent details unavailable") {
		t.Errorf("gaps = %+v", rep.CheckGaps)
	}
}

func TestRetiredButStillRunningShowsTheDrift(t *testing.T) {
	e := machinesEnv()
	e.Machines[1].ProviderID = "9101" // retired, yet the guest answers
	o := obs(t, run(provInputs(), e), "machine", "infra/prod/old-box")
	if o.State != "present" || o.Availability != "available" || o.Expected != "not_expected" || !strings.Contains(o.Detail, "running although lifecycle is retired") || !o.Attention() {
		t.Errorf("old-box = %+v", o)
	}
}

func TestUnavailableProviderIsNeverAMissingMachine(t *testing.T) {
	in := provInputs()
	in.Resources, in.ProvidersChecked = nil, nil
	in.GuestsUnavailable = []string{"proxmox"}
	rep := run(in, machinesEnv())
	for _, n := range []string{"worker-1", "gone", "rebuilt"} {
		if o := obs(t, rep, "machine", "infra/prod/"+n); o.State != "unknown" || o.Availability != "unknown" {
			t.Errorf("%s = %+v, want unknown", n, o)
		}
	}
	in = provInputs()
	in.ProvidersChecked = []string{"hetzner"}
	if o := obs(t, run(in, machinesEnv()), "machine", "infra/prod/gone"); o.State != "unknown" {
		t.Errorf("gone = %+v, want unknown while proxmox was not read", o)
	}
}

type fakeProvider struct {
	res []providers.Resource
	err error
}

func (f fakeProvider) Name() string                        { return "proxmox" }
func (f fakeProvider) List() ([]providers.Resource, error) { return f.res, f.err }

func TestEmptySuccessfulListingConfirmsMissingAndFailedOneDoesNot(t *testing.T) {
	e := &registry.Env{Project: "infra", Env: "prod", Machines: []*registry.Machine{{Name: "gone", Class: "dev", Provider: "proxmox", ProviderID: "9103"}}}
	read := func(p providers.Provider) Inputs {
		res, gathered, _ := providers.Gather([]providers.Provider{p})
		return Inputs{Now: t0, Resources: res, ProvidersChecked: gathered}
	}
	if o := obs(t, run(read(fakeProvider{}), e), "machine", "infra/prod/gone"); o.State != "missing" {
		t.Errorf("empty inventory that was read: %+v", o)
	}
	if o := obs(t, run(read(fakeProvider{err: errors.New("boom")}), e), "machine", "infra/prod/gone"); o.State != "unknown" {
		t.Errorf("failed inventory: %+v", o)
	}
}

func TestProviderWithoutOperationalStateIsNotAvailable(t *testing.T) {
	in := provInputs()
	in.Resources[0].Status = ""
	if o := obs(t, run(in, machinesEnv()), "machine", "infra/prod/worker-1"); o.Availability != "unknown" {
		t.Errorf("worker-1 = %+v", o)
	}
}

func TestGuestReadFailureIsAGapNotAnAgentlessGuest(t *testing.T) {
	in := provInputs()
	in.GuestsUnavailable = []string{"proxmox"}
	if rep := run(in, machinesEnv()); !hasGap(rep, "infra/prod/worker-1", "guest agent readings not read") {
		t.Errorf("gaps = %+v", rep.CheckGaps)
	}
}

func TestFindingsAndObservationsShareOneReadOfEachSource(t *testing.T) {
	e := &registry.Env{Project: "p", Env: "prod", Services: []*registry.Service{{
		Name: "web", Role: registry.RoleApp, Connect: registry.ConnectTailscaleSSH, Host: "web",
		Provider: "hetzner", ProviderID: "7"}}}
	in := Inputs{Now: t0, Status: &tailnet.Status{Nodes: []*tailnet.Node{{Host: "web", Online: true}}},
		Resources: []providers.Resource{}, ProvidersChecked: []string{"hetzner"}}
	rep := run(in, e)
	var found bool
	for _, f := range rep.Findings {
		found = found || (f.Severity == SevError && strings.Contains(f.Message, "no longer exists"))
	}
	o := obs(t, rep, "service", "p/prod/web")
	if !found || o.State != "missing" || o.Source != "tailscale+hetzner" || o.Availability != "unavailable" {
		t.Errorf("finding=%v observation=%+v", found, o)
	}
}

func TestOfflineNodeIsStampedWithTheReadingTime(t *testing.T) {
	e := &registry.Env{Project: "p", Env: "prod", Services: []*registry.Service{{Name: "web", Role: registry.RoleApp, Connect: registry.ConnectTailscaleSSH, Host: "web"}}}
	in := Inputs{Now: t0, Status: &tailnet.Status{Nodes: []*tailnet.Node{{Host: "web", Online: false}}}}
	o := obs(t, run(in, e), "service", "p/prod/web")
	if o.Availability != "unavailable" || o.Freshness != "live" || o.ObservedAt != "2030-01-07T09:00:00Z" {
		t.Errorf("web = %+v", o)
	}
}

func TestServiceUnitStateSetsAvailabilityAndGaps(t *testing.T) {
	mk := func() *registry.Env {
		return &registry.Env{Project: "p", Env: "prod", Services: []*registry.Service{{Name: "api", Role: registry.RoleApp, Connect: registry.ConnectSSH, Host: "api.example.com", Machine: "api-box", Logs: &registry.Logs{Unit: "api.service"}}}}
	}
	fresh := newTel(t0).unit("api-box", "api.service", "failed").unit("api-box", "ssh.service", "active")
	if o := obs(t, run(withTel(fresh.done()), mk()), "service", "p/prod/api"); o.State != "unit_failed" || o.Availability != "unavailable" || o.Source != "fleet telemetry" {
		t.Errorf("failed unit: %+v", o)
	}
	ok := newTel(t0).unit("api-box", "api.service", "active")
	if o := obs(t, run(withTel(ok.done()), mk()), "service", "p/prod/api"); o.State != "present" || o.Availability != "available" {
		t.Errorf("active unit: %+v", o)
	}
	in := Inputs{Now: t0, TelemetrySkipped: "no metrics store address"}
	rep := run(in, mk())
	if o := obs(t, rep, "service", "p/prod/api"); o.State != "unknown" || !hasGap(rep, "p/prod/api", "no metrics store address") {
		t.Errorf("unread telemetry: %+v gaps=%+v", o, rep.CheckGaps)
	}
	old := newTel(t0.Add(-time.Hour)).unit("api-box", "api.service", "active")
	rep = run(withTel(old.done()), mk())
	if o := obs(t, rep, "service", "p/prod/api"); o.State != "unknown" || o.Freshness != "stale" || o.Availability != "unknown" {
		t.Errorf("stale unit: %+v", o)
	}
}

func TestMondayCaptureResolvesToTheRecordUnit(t *testing.T) {
	rep := run(withTel(mondayTel(t0.Add(-time.Minute), record).done()), opsEnv())
	o := obs(t, rep, "job", "example-ops/prod/weekly-backup")
	if o.State != "installed" || o.Target != record || o.RegisteredUnit != record || o.Source != "fleet telemetry" ||
		o.Freshness != "fresh" || o.LastTrigger == "" || o.ObservedAt != "2030-01-07T08:59:00Z" || o.Availability != "available" {
		t.Errorf("monday = %+v", o)
	}
	// The preflight unit is active, the record unit has no reading: the
	// trigger time must not read as a run.
	if o.Execution != "not_observed" {
		t.Errorf("execution = %q, want not_observed", o.Execution)
	}
}

func TestOnlyTheExactTargetUnitSpeaksForExecution(t *testing.T) {
	cases := []struct{ state, want string }{
		{"failed", "failed"}, {"activating", "in_progress"}, {"active", "in_progress"},
		{"inactive", "not_observed"}, // never ran, or ran: telemetry cannot say
	}
	for _, c := range cases {
		tl := mondayTel(t0, record).unit(core, record, c.state)
		if o := obs(t, run(withTel(tl.done()), opsEnv()), "job", "example-ops/prod/weekly-backup"); o.Execution != c.want {
			t.Errorf("record %s: execution = %q, want %s", c.state, o.Execution, c.want)
		}
	}
	// A stale target reading says nothing about now.
	tl := mondayTel(t0, record)
	tl.Units = append(tl.Units, UnitReading{Machine: core, Unit: record, State: "failed", At: t0.Add(-time.Hour)})
	if o := obs(t, run(withTel(tl.done()), opsEnv()), "job", "example-ops/prod/weekly-backup"); o.Execution != "not_observed" {
		t.Errorf("stale failed reading counted: %+v", o)
	}
}

func TestPreflightTriggerCannotSatisfyTheRecordingCheck(t *testing.T) {
	rep := run(withTel(mondayTel(t0, preflight).done()), opsEnv())
	o := obs(t, rep, "job", "example-ops/prod/weekly-backup")
	// The only installed timer starts the preflight unit, so the recording is not scheduled.
	if o.State != "absent" || o.Target != "" || o.Execution != "" || o.RegisteredUnit != record {
		t.Errorf("monday = %+v", o)
	}
}

func TestTriggerNotReportedStaysUnresolved(t *testing.T) {
	rep := run(withTel(mondayTel(t0, "").done()), opsEnv())
	o := obs(t, rep, "job", "example-ops/prod/weekly-backup")
	if o.State != "unresolved" || o.Target != "" || o.RegisteredUnit != record || !hasGap(rep, o.Ref, "installed trigger unit not reported") {
		t.Errorf("monday = %+v gaps=%+v", o, rep.CheckGaps)
	}
}

func TestScheduledJobStates(t *testing.T) {
	env := func() *registry.Env {
		e := opsEnv()
		e.Jobs = []*registry.Job{
			{Name: "stray", Selector: "timer/" + core + "/stray.timer"},
			{Name: "paused", Selector: "timer/" + core + "/paused.timer", Status: registry.StatusSuspended, StatusReason: "holiday"},
			{Name: "elsewhere", Selector: "timer/other/x.timer"},
			{Name: "nosel"},
			{Name: "sched", Selector: "sched/p/x"},
		}
		return e
	}
	rep := run(withTel(mondayTel(t0, record).done()), env())
	if o := obs(t, rep, "job", "example-ops/prod/stray"); o.State != "absent" || o.Availability != "unavailable" || o.Freshness != "fresh" {
		t.Errorf("stray = %+v", o) // authoritative absence
	}
	// Deliberate disablement: intent says not expected, absence needs no gap.
	o := obs(t, rep, "job", "example-ops/prod/paused")
	if o.Lifecycle != "suspended" || o.Expected != "not_expected" || o.State != "absent" || o.Attention() {
		t.Errorf("paused = %+v", o)
	}
	if o := obs(t, rep, "job", "example-ops/prod/elsewhere"); o.State != "unknown" || o.Freshness != "missing" || !hasGap(rep, o.Ref, "no telemetry from machine other") {
		t.Errorf("elsewhere = %+v", o)
	}
	if o := obs(t, rep, "job", "example-ops/prod/nosel"); o.State != "unresolved" {
		t.Errorf("nosel = %+v", o)
	}
	if o := obs(t, rep, "job", "example-ops/prod/sched"); o.State != "unknown" || !hasGap(rep, o.Ref, "scheduler-owned") {
		t.Errorf("sched = %+v", o)
	}
	// Stale telemetry cannot prove absence.
	rep = run(withTel(mondayTel(t0.Add(-time.Hour), record).done()), env())
	if o := obs(t, rep, "job", "example-ops/prod/stray"); o.State != "unknown" || o.Freshness != "stale" {
		t.Errorf("stale stray = %+v", o)
	}
	// Telemetry not read at all.
	in := Inputs{Now: t0, TelemetrySkipped: "no metrics store address"}
	rep = run(in, env())
	if o := obs(t, rep, "job", "example-ops/prod/weekly-backup"); o.State != "unknown" || o.Freshness != "unchecked" || !hasGap(rep, o.Ref, "no metrics store address") {
		t.Errorf("unread = %+v", o)
	}
	// One failed part leaves the rest readable.
	tl := mondayTel(t0, record).done()
	tl.Unread = []string{PartUnits}
	o = obs(t, run(withTel(tl), opsEnv()), "job", "example-ops/prod/weekly-backup")
	if o.State != "installed" || o.Target != record || o.Availability != "unknown" || o.Execution != "not_observed" {
		t.Errorf("units unread = %+v", o)
	}
	tl.Unread = []string{PartTimers}
	rep = run(withTel(tl), opsEnv())
	if o := obs(t, rep, "job", "example-ops/prod/weekly-backup"); o.State != "unknown" || !hasGap(rep, o.Ref, "timers telemetry not read") {
		t.Errorf("timers unread = %+v", o)
	}
}

func TestFreshnessComesFromTheTimersOwnSample(t *testing.T) {
	tl := mondayTel(t0, record)
	for i := range tl.Timers {
		tl.Timers[i].At = t0.Add(-time.Hour) // timer sample old, ssh and installed fresh
	}
	rep := run(withTel(tl.done()), opsEnv())
	if o := obs(t, rep, "job", "example-ops/prod/weekly-backup"); o.State != "unknown" || o.Freshness != "stale" {
		t.Errorf("monday = %+v", o)
	}
}

func TestInstalledTimerMissingFromTimerSeriesIsNotAbsent(t *testing.T) {
	tl := newTel(t0).unit(core, "ssh.service", "active").installed(core, mondayTmr).unit(core, mondayTmr, "inactive")
	e := opsEnv()
	e.Jobs = []*registry.Job{{Name: "monday-timer", Selector: "timer/" + core + "/" + mondayTmr}}
	rep := run(withTel(tl.done()), e)
	o := obs(t, rep, "job", "example-ops/prod/monday-timer")
	if o.State != "unresolved" || o.Availability != "unavailable" || !strings.Contains(o.Detail, "timer unit is inactive") {
		t.Errorf("job = %+v", o)
	}
}

func TestRepeatedBundlesCreateOneInstalledJobOwnedByItsTrigger(t *testing.T) {
	env := operatorEnv()
	// worker-1 has one installed intake timer; three services package the file.
	base := func() *tel {
		return newTel(t0).unit(worker, "ssh.service", "active").timer(worker, intakeTmr, intakeSvc).unit(worker, intakeSvc, "inactive")
	}
	rep := run(withTel(base().done()), env)
	jobs := 0
	for _, o := range rep.Observations {
		if o.Kind == "job" && o.Target != "" {
			jobs++
			if o.Ref != "example-jobs/prod/intake" || o.Target != intakeSvc {
				t.Errorf("wrong owner: %+v", o)
			}
		}
	}
	if jobs != 1 {
		t.Errorf("%d installed jobs, want 1", jobs)
	}
	for _, n := range []string{"queue-reader", "queue-writer", "queue-monitor"} {
		for _, o := range rep.Observations {
			if o.Kind == "job" && o.Ref == "example-jobs/prod/"+n {
				t.Errorf("%s packages the timer but runs no schedule: %+v", n, o)
			}
		}
	}
	// service-review's timer is not installed and every installed timer names its trigger.
	if o := obs(t, rep, "job", "example-jobs/prod/service-review"); o.State != "absent" {
		t.Errorf("service-review = %+v", o)
	}
	// With no trigger evidence nothing owns the timer.
	tl := base().done()
	tl.Timers[0].Trigger = ""
	rep = run(withTel(tl), env)
	for _, o := range rep.Observations {
		if o.Kind == "job" && (o.Target != "" || o.State == "absent") {
			t.Errorf("ownership or absence without trigger evidence: %+v", o)
		}
	}
	if o := obs(t, rep, "job", "example-jobs/prod/intake"); o.State != "unresolved" || o.RegisteredUnit != intakeSvc {
		t.Errorf("intake = %+v", o)
	}
}

func TestExplicitJobAndCronServiceShareOneInstalledTimer(t *testing.T) {
	e := opsEnv()
	e.Jobs = []*registry.Job{{Name: "monday-timer", Selector: "timer/" + core + "/" + mondayTmr}}
	rep := run(withTel(mondayTel(t0, record).done()), e)
	n := 0
	for _, o := range rep.Observations {
		if o.Kind == "job" && o.Target == record {
			n++
		}
	}
	if n != 1 || obs(t, rep, "job", "example-ops/prod/weekly-backup").State != "duplicate" {
		t.Errorf("observations = %+v", rep.Observations)
	}
}

func TestTriggerMatchesRegisteredUnitOnTheTimersMachineOnly(t *testing.T) {
	guard := "service-repair-guard.service"
	e := operatorEnv()
	e.Jobs = []*registry.Job{{Name: "guard", Selector: "timer/" + core + "/guard.timer"}}
	tl := newTel(t0).unit(core, "ssh.service", "active").timer(core, "guard.timer", guard)
	// Registered on five machines, but only one is this timer's.
	if o := obs(t, run(withTel(tl.done()), e), "job", "example-jobs/prod/guard"); o.Target != guard {
		t.Errorf("guard = %+v", o)
	}
	// A second registration on the same machine is ambiguous.
	e.Services = append(e.Services, &registry.Service{Name: "dup", Role: registry.RoleApp, Connect: registry.ConnectSSH, Host: "h", Machine: core, Logs: &registry.Logs{Unit: guard}})
	rep := run(withTel(tl.done()), e)
	if o := obs(t, rep, "job", "example-jobs/prod/guard"); o.State != "unresolved" || o.Target != "" || !hasGap(rep, o.Ref, "more than one registered service") {
		t.Errorf("guard = %+v", o)
	}
	// A unit registered only on other machines does not own it.
	e = operatorEnv()
	e.Jobs = []*registry.Job{{Name: "guard", Selector: "timer/" + worker + "/guard.timer"}}
	tl = newTel(t0).unit(worker, "ssh.service", "active").timer(worker, "guard.timer", guard)
	if o := obs(t, run(withTel(tl.done()), e), "job", "example-jobs/prod/guard"); o.State != "unresolved" || o.Target != "" {
		t.Errorf("guard on worker = %+v", o)
	}
}

func TestIdenticalInputsGiveIdenticalObservations(t *testing.T) {
	a, _ := json.Marshal(run(withTel(mondayTel(t0, record).done()), opsEnv()))
	b, _ := json.Marshal(run(withTel(mondayTel(t0, record).done()), opsEnv()))
	if string(a) != string(b) {
		t.Errorf("reports differ:\n%s\n%s", a, b)
	}
}

func TestObservationsLeakNothingFromTheManifest(t *testing.T) {
	e := opsEnv()
	svc := e.Services[0]
	svc.Secrets = map[string]string{"K": "op://vault/SENTINEL-SECRET/k"}
	svc.ConnectionSecret = "SENTINEL-CONN"
	svc.Env = map[string]string{"X": "SENTINEL-ENV"}
	svc.Deploy = &registry.Deploy{Method: "script", Command: "SENTINEL-DEPLOY", Path: "/srv/SENTINEL-PATH"}
	rep := run(withTel(mondayTel(t0, record).done()), e)
	out, _ := json.Marshal(rep)
	if strings.Contains(string(out), "SENTINEL") {
		t.Errorf("manifest data in output: %s", out)
	}
}
