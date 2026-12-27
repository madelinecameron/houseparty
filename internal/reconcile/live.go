package reconcile

import (
	"fmt"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/providers"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/workplace-protocols/tailnet"
)

// TelemetryMaxAge is how old a fleet telemetry sample may be before it stops
// counting as current.
const TelemetryMaxAge = 15 * time.Minute

// Observation is what the registry intends for one machine, service or
// scheduled job next to what live sources show. Every field is chosen here;
// nothing is copied wholesale from a manifest, so secrets and deployment
// configuration cannot reach the output.
type Observation struct {
	Kind      string `json:"kind"` // machine|service|job
	Ref       string `json:"ref"`
	Lifecycle string `json:"lifecycle"` // the registry's decision: active|suspended|retired
	// Expected is what the lifecycle implies: available, or not_expected for a
	// suspended or retired target. Availability is what was observed.
	Expected     string `json:"expected"`
	State        string `json:"state"`
	Availability string `json:"availability"` // available|unavailable|unknown
	Source       string `json:"source"`       // where the observation came from
	ObservedAt   string `json:"observed_at,omitempty"`
	Freshness    string `json:"freshness"` // live|fresh|stale|missing|unchecked
	// RegisteredUnit is the log unit the registry names for a scheduled job.
	RegisteredUnit string `json:"registered_unit,omitempty"`
	// Target is the unit the installed timer starts, set only when it matches
	// a registered log unit on the timer's machine.
	Target      string `json:"target,omitempty"`
	LastTrigger string `json:"last_trigger,omitempty"`
	// Execution is what the exact target unit shows: failed, in_progress or
	// not_observed. No telemetry here proves a completed run, so success is
	// never claimed, and a trigger time alone is not a run.
	Execution string `json:"execution,omitempty"`
	Detail    string `json:"detail,omitempty"`
}

// CheckGap names something that could not be checked, so an unknown is never
// read as an absence.
type CheckGap struct {
	Ref    string `json:"ref"`
	Source string `json:"source"`
	Reason string `json:"reason"`
}

// Telemetry parts, for Telemetry.Unread.
const (
	PartUnits     = "units"
	PartInstalled = "installed"
	PartTriggers  = "triggers"
	PartTimers    = "timers"
)

// Telemetry is what the fleet's telemetry store reports. Each reading carries
// the time of its own sample.
type Telemetry struct {
	Units     []UnitReading  // systemd unit states
	Installed []UnitReading  // unit files installed on each machine
	Timers    []TimerReading // installed timers
	// Unread names the parts that could not be read.
	Unread []string
}

func (t *Telemetry) read(part string) bool {
	for _, p := range t.Unread {
		if p == part {
			return false
		}
	}
	return true
}

// UnitReading is one systemd unit on one machine.
type UnitReading struct {
	Machine string
	Unit    string
	State   string // active|inactive|failed|...; empty for an installed-file reading
	At      time.Time
}

// TimerReading is one installed timer. Trigger is the unit the installed timer
// starts, empty when telemetry does not say.
type TimerReading struct {
	Machine     string
	Timer       string
	Trigger     string
	LastTrigger time.Time
	At          time.Time
}

const (
	freshLive      = "live"
	freshFresh     = "fresh"
	freshStale     = "stale"
	freshMissing   = "missing"
	freshUnchecked = "unchecked"
)

// srcResult is what one live source says about one target. Findings and
// observations are both built from it, so they cannot disagree.
type srcResult struct {
	Source       string
	State        string // present|missing|replaced|unit_failed|unit_inactive|unit_missing|unknown
	Availability string // available|unavailable|unknown
	Freshness    string
	At           time.Time
	Detail       string
	Gaps         []string
	Node         *tailnet.Node
	Res          *providers.Resource
}

func unknownSrc(source, gap string) srcResult {
	return srcResult{Source: source, State: "unknown", Availability: "unknown", Freshness: freshUnchecked, Gaps: []string{gap}}
}

// consulted reports whether a provider's inventory was read. An empty
// inventory that was read counts: ProvidersChecked says who answered.
func (in Inputs) consulted(provider string) bool {
	if len(in.ProvidersChecked) > 0 {
		return in.checked(provider)
	}
	return in.Resources != nil
}

func (in Inputs) guestsUnavailable(provider string) bool {
	for _, p := range in.GuestsUnavailable {
		if p == provider {
			return true
		}
	}
	return false
}

func (in Inputs) find(provider, id string) *providers.Resource {
	for i := range in.Resources {
		if in.Resources[i].Provider == provider && in.Resources[i].ID == id {
			return &in.Resources[i]
		}
	}
	return nil
}

func (in Inputs) findByName(provider, name string) *providers.Resource {
	for i := range in.Resources {
		if in.Resources[i].Provider == provider && in.Resources[i].Name == name {
			return &in.Resources[i]
		}
	}
	return nil
}

func (in Inputs) now() time.Time {
	if in.Now.IsZero() {
		return time.Now()
	}
	return in.Now
}

// readTailnet is the tailnet's answer for a host-bound service, or nil when
// the service is not checked there.
func (in Inputs) readTailnet(svc *registry.Service) *srcResult {
	if svc.Host == "" || !needsTailnet(svc) {
		return nil
	}
	if in.Status == nil {
		r := unknownSrc("tailscale", "tailnet not read")
		return &r
	}
	r := srcResult{Source: "tailscale", Freshness: freshLive, At: in.now()}
	r.Node = in.Status.Lookup(svc.Host)
	switch {
	case r.Node == nil:
		r.State, r.Availability, r.Detail = "missing", "unavailable", "host is not on the tailnet"
	case !r.Node.Online:
		r.State, r.Availability, r.Detail = "present", "unavailable", "tailnet node is offline"
	default:
		r.State, r.Availability = "present", "available"
	}
	return &r
}

// readProvider is a provider's answer for one resource, or nil when the
// target names no resource. A provider that was not read leaves the state
// unknown: a missing reading is not a missing machine.
func (in Inputs) readProvider(provider, id, name string, replaceable bool) *srcResult {
	if provider == "" && id == "" {
		return nil
	}
	if id == "" {
		r := unknownSrc(provider, "no provider_id declared")
		return &r
	}
	if !in.consulted(provider) {
		r := unknownSrc(provider, "provider inventory not read")
		return &r
	}
	r := srcResult{Source: provider, Freshness: freshLive, At: in.now()}
	r.Res = in.find(provider, id)
	if r.Res == nil {
		if other := in.findByName(provider, name); replaceable && other != nil {
			r.State, r.Availability = "replaced", "unknown"
			r.Detail = fmt.Sprintf("provider id %s is gone; %s has a resource of the same name with id %s", id, provider, other.ID)
			return &r
		}
		r.State, r.Availability = "missing", "unavailable"
		r.Detail = fmt.Sprintf("%s inventory was read and has no resource %s", provider, id)
		return &r
	}
	r.State = "present"
	switch {
	case r.Res.Status == "":
		r.Availability = "unknown" // the provider gave no operational state
	case isDown(r.Res.Status):
		r.Availability, r.Detail = "unavailable", "provider reports "+r.Res.Status
	default:
		r.Availability = "available"
	}
	if r.Availability == "unavailable" {
		return &r
	}
	if in.guestsUnavailable(provider) {
		r.Gaps = append(r.Gaps, "guest agent readings not read")
	} else if g := in.guest(provider, id); g != nil && g.Hostname == "" && g.TailnetAddr == "" {
		r.Gaps = append(r.Gaps, "guest agent details unavailable")
	}
	return &r
}

type observer struct {
	rep   *Report
	in    Inputs
	now   time.Time
	scope []*registry.Env
	gaps  map[CheckGap]bool
	mute  bool // a suspended or retired target needs no gaps
	// installed jobs seen, by machine/timer, so one timer is reported once
	installed map[string]string
}

func (o *observer) gap(ref, source, reason string) {
	g := CheckGap{ref, source, reason}
	if o.mute || o.gaps[g] {
		return
	}
	o.gaps[g] = true
	o.rep.CheckGaps = append(o.rep.CheckGaps, g)
}

func stamp(t time.Time) string { return t.UTC().Format(time.RFC3339) }

func (o *observer) isStale(at time.Time) bool { return o.now.Sub(at) > TelemetryMaxAge }

func observe(rep *Report, scope []*registry.Env, in Inputs) {
	o := &observer{rep: rep, in: in, now: in.now(), scope: scope, gaps: map[CheckGap]bool{}, installed: map[string]string{}}
	rep.Observations = []Observation{}
	rep.CheckGaps = []CheckGap{}
	for _, env := range scope {
		for _, m := range env.Machines {
			o.machine(env, m)
		}
		for _, svc := range env.Services {
			o.service(env, svc)
		}
		for _, job := range env.Jobs {
			o.job(env, job)
		}
		for _, svc := range env.Services {
			if svc.Role == registry.RoleCron {
				o.cron(env, svc)
			}
		}
	}
}

// begin starts an observation and sets what the lifecycle implies. A
// suspended or retired target is still read: the registry's decision is the
// intent, and what is running beside it is the drift.
func (o *observer) begin(kind, ref string, status registry.Status) Observation {
	o.mute = status != registry.StatusActive
	ob := Observation{Kind: kind, Ref: ref, Lifecycle: string(status), Expected: "available"}
	if o.mute {
		ob.Expected = "not_expected"
	}
	return ob
}

func (o *observer) finish(ob Observation) {
	if o.mute && ob.Availability == "available" {
		ob.Detail = strings.TrimSpace(ob.Detail + " running although lifecycle is " + ob.Lifecycle)
	}
	o.mute = false
	o.rep.Observations = append(o.rep.Observations, ob)
}

var freshRank = map[string]int{freshLive: 0, freshFresh: 1, freshUnchecked: 2, freshMissing: 3, freshStale: 4}
var stateRank = map[string]int{"unknown": 0, "present": 1, "unit_inactive": 2, "unit_failed": 3, "unit_missing": 3, "replaced": 4, "missing": 5}

// merge folds per-source results into the observation: the worst state and
// availability, the oldest sample and the least fresh source.
func (o *observer) merge(ob *Observation, ref string, srcs []srcResult) {
	var names, details []string
	ob.State, ob.Availability, ob.Freshness = "unknown", "available", freshLive
	allUnknown := true
	var oldest time.Time
	for _, s := range srcs {
		names = append(names, s.Source)
		for _, g := range s.Gaps {
			o.gap(ref, s.Source, g)
		}
		if s.Detail != "" {
			details = append(details, s.Detail)
		}
		if stateRank[s.State] > stateRank[ob.State] {
			ob.State = s.State
		}
		switch {
		case s.Availability == "unavailable":
			ob.Availability = "unavailable"
		case s.Availability == "unknown" && ob.Availability != "unavailable":
			ob.Availability = "unknown"
		}
		if s.State != "unknown" {
			allUnknown = false
		}
		if freshRank[s.Freshness] > freshRank[ob.Freshness] {
			ob.Freshness = s.Freshness
		}
		if !s.At.IsZero() && (oldest.IsZero() || s.At.Before(oldest)) {
			oldest = s.At
		}
	}
	if allUnknown {
		ob.Availability = "unknown"
	}
	ob.Source = strings.Join(names, "+")
	if !oldest.IsZero() {
		ob.ObservedAt = stamp(oldest)
	}
	ob.Detail = strings.Join(details, "; ")
}

func (o *observer) machine(env *registry.Env, m *registry.Machine) {
	ref := registry.Ref{Project: env.Project, Env: env.Env, Service: m.Name}.String()
	ob := o.begin("machine", ref, m.StatusOrDefault())
	r := o.in.readProvider(m.Provider, m.ProviderID, m.Name, true)
	if r == nil {
		u := unknownSrc(m.Provider, "no provider_id declared")
		r = &u
	}
	o.merge(&ob, ref, []srcResult{*r})
	o.finish(ob)
}

func machineOf(svc *registry.Service) string {
	if svc.Machine != "" {
		return svc.Machine
	}
	return registry.ShortHost(svc.Host)
}

func (o *observer) service(env *registry.Env, svc *registry.Service) {
	ref := registry.Ref{Project: env.Project, Env: env.Env, Service: svc.Name}.String()
	ob := o.begin("service", ref, svc.StatusOrDefault())
	var srcs []srcResult
	if r := o.in.readTailnet(svc); r != nil {
		srcs = append(srcs, *r)
	}
	if svc.ProviderID != "" {
		srcs = append(srcs, *o.in.readProvider(svc.Provider, svc.ProviderID, svc.Name, false))
	}
	// A cron service's unit is inactive between runs; its schedule is the job
	// observation, not this one.
	if unit := svc.LogSelectors().Unit; unit != "" && svc.Role != registry.RoleCron {
		srcs = append(srcs, o.readUnit(machineOf(svc), unit))
	}
	if len(srcs) == 0 {
		srcs = append(srcs, unknownSrc("registry", "no live source applies"))
	}
	o.merge(&ob, ref, srcs)
	o.finish(ob)
}

func (o *observer) telemetryReason() string {
	if o.in.TelemetrySkipped != "" {
		return o.in.TelemetrySkipped
	}
	return "fleet telemetry not read"
}

// readUnit is a registered log unit's state from fleet telemetry.
func (o *observer) readUnit(machine, unit string) srcResult {
	const src = "fleet telemetry"
	t := o.in.Telemetry
	switch {
	case t == nil:
		return unknownSrc(src, o.telemetryReason())
	case !t.read(PartUnits):
		return unknownSrc(src, "unit states not read")
	case machine == "":
		return unknownSrc(src, "service names no machine")
	}
	var newest time.Time
	for _, u := range t.Units {
		if u.Machine == machine && u.At.After(newest) {
			newest = u.At
		}
	}
	if newest.IsZero() {
		r := unknownSrc(src, "no telemetry from machine "+machine)
		r.Freshness = freshMissing
		return r
	}
	u := o.unit(machine, unit)
	if u == nil {
		if o.isStale(newest) {
			r := unknownSrc(src, "telemetry from machine "+machine+" is stale")
			r.Freshness, r.At = freshStale, newest
			return r
		}
		return srcResult{Source: src, State: "unit_missing", Availability: "unavailable", Freshness: freshFresh, At: newest,
			Detail: "unit " + unit + " is not in current telemetry"}
	}
	if o.isStale(u.At) {
		r := unknownSrc(src, "unit "+unit+" reading is stale")
		r.Freshness, r.At = freshStale, u.At
		return r
	}
	r := srcResult{Source: src, Freshness: freshFresh, At: u.At, Detail: "unit " + unit + " is " + u.State}
	switch u.State {
	case "active":
		r.State, r.Availability = "present", "available"
	case "failed":
		r.State, r.Availability = "unit_failed", "unavailable"
	default:
		r.State, r.Availability = "unit_inactive", "unavailable"
	}
	return r
}

func (o *observer) unit(machine, unit string) *UnitReading {
	if o.in.Telemetry == nil {
		return nil
	}
	for i := range o.in.Telemetry.Units {
		u := &o.in.Telemetry.Units[i]
		if u.Machine == machine && u.Unit == unit {
			return u
		}
	}
	return nil
}

// job is an explicitly declared scheduled job.
func (o *observer) job(env *registry.Env, job *registry.Job) {
	ref := registry.Ref{Project: env.Project, Env: env.Env, Service: job.Name}.String()
	ob := o.begin("job", ref, job.StatusOrDefault())
	ob.Source, ob.State, ob.Availability, ob.Freshness = "registry", "unknown", "unknown", freshUnchecked
	switch {
	case job.Selector == "":
		ob.State = "unresolved"
		ob.Detail = "job declares no selector"
		o.gap(ref, "registry", "job declares no selector")
	case strings.HasPrefix(job.Selector, "sched/"):
		ob.Source = "scheduler"
		o.gap(ref, "scheduler", "scheduler-owned job is not read")
	default: // timer/<machine>/<unit>
		parts := strings.SplitN(job.Selector, "/", 3)
		o.schedule(&ob, ref, parts[1], parts[2], "")
	}
	o.finish(ob)
}

// cron is a scheduled service. Its timer is found by the unit it starts, which
// must be the service's registered log unit on its machine.
func (o *observer) cron(env *registry.Env, svc *registry.Service) {
	ref := registry.Ref{Project: env.Project, Env: env.Env, Service: svc.Name}.String()
	ob := o.begin("job", ref, svc.StatusOrDefault())
	ob.Source, ob.State, ob.Availability, ob.Freshness = "registry", "unknown", "unknown", freshUnchecked
	machine, unit := machineOf(svc), svc.LogSelectors().Unit
	ob.RegisteredUnit = unit
	switch {
	case machine == "":
		ob.State = "unresolved"
		o.gap(ref, "registry", "service names no machine")
	case unit == "":
		ob.State = "unresolved"
		ob.Detail = "service registers no log unit"
		o.gap(ref, "registry", "service registers no log unit")
	default:
		o.schedule(&ob, ref, machine, "", unit)
	}
	o.finish(ob)
}

func (o *observer) timersOn(machine string) []*TimerReading {
	var out []*TimerReading
	for i := range o.in.Telemetry.Timers {
		if o.in.Telemetry.Timers[i].Machine == machine {
			out = append(out, &o.in.Telemetry.Timers[i])
		}
	}
	return out
}

// schedule reads the installed timer behind a job into ob. timer names the
// timer when the registry does; otherwise it is found by regUnit, the unit it
// must start.
func (o *observer) schedule(ob *Observation, ref, machine, timer, regUnit string) {
	const src = "fleet telemetry"
	ob.Source = src
	gap := func(reason string) { o.gap(ref, src, reason) }
	t := o.in.Telemetry
	if t == nil {
		gap(o.telemetryReason())
		return
	}
	for _, part := range []string{PartTimers, PartInstalled} {
		if !t.read(part) {
			gap(part + " telemetry not read")
			return
		}
	}
	installed := map[string]bool{}
	var instAt time.Time
	for _, u := range t.Installed {
		if u.Machine == machine {
			installed[u.Unit] = true
			if u.At.After(instAt) {
				instAt = u.At
			}
		}
	}
	timers := o.timersOn(machine)
	if instAt.IsZero() && len(timers) == 0 {
		ob.Freshness = freshMissing
		gap("no telemetry from machine " + machine)
		return
	}
	unresolved := func(detail, reason string) {
		ob.State, ob.Detail = "unresolved", detail
		gap(reason)
	}
	// stale marks the observation unknown when its evidence is too old to
	// support a state.
	stale := func(at time.Time) bool {
		if !o.isStale(at) {
			return false
		}
		ob.Freshness, ob.ObservedAt = freshStale, stamp(at)
		gap("telemetry from machine " + machine + " is stale")
		return true
	}

	if timer == "" {
		var cands []*TimerReading
		untriggered := false
		for _, tr := range timers {
			switch {
			case tr.Trigger == "":
				untriggered = true
			case tr.Trigger == regUnit:
				cands = append(cands, tr)
			}
		}
		switch {
		case len(cands) > 1:
			unresolved("more than one installed timer starts "+regUnit, "more than one installed timer starts the registered unit")
			return
		case len(cands) == 1:
			timer = cands[0].Timer
		case untriggered:
			unresolved("installed timers do not report which unit they start", "installed trigger unit not reported")
			return
		default:
			// Every installed timer names its trigger and none starts the
			// registered unit.
			newest := instAt
			for _, tr := range timers {
				if tr.At.After(newest) {
					newest = tr.At
				}
			}
			if stale(newest) {
				return
			}
			ob.State, ob.Availability, ob.Freshness, ob.ObservedAt = "absent", "unavailable", freshFresh, stamp(newest)
			ob.Detail = "no installed timer starts " + regUnit
			return
		}
	}

	key := machine + "/" + timer
	if first, dup := o.installed[key]; dup {
		ob.State, ob.Availability, ob.Freshness = "duplicate", "unknown", freshUnchecked
		ob.Detail = "same installed timer as " + first + "; reported once there"
		return
	}
	o.installed[key] = ref

	var tr *TimerReading
	for _, c := range timers {
		if c.Timer == timer {
			tr = c
		}
	}
	at := instAt
	if tr != nil {
		at = tr.At
	}
	if stale(at) {
		return
	}
	ob.Freshness, ob.ObservedAt = freshFresh, stamp(at)
	if tr == nil && !installed[timer] {
		ob.State, ob.Availability = "absent", "unavailable"
		ob.Detail = "current telemetry from " + machine + " lists no timer " + timer
		return
	}
	ob.State = "installed"
	switch u := o.unit(machine, timer); {
	case u == nil || !t.read(PartUnits) || o.isStale(u.At):
		ob.Availability = "unknown"
		gap("state of timer " + timer + " not reported")
	case u.State == "active":
		ob.Availability = "available"
	default:
		ob.Availability, ob.Detail = "unavailable", "timer unit is "+u.State
	}
	if tr == nil || tr.Trigger == "" {
		ob.State = "unresolved"
		ob.Detail = strings.TrimSpace(ob.Detail + " installed timer does not report which unit it starts")
		gap("installed trigger unit not reported")
		return
	}
	if !tr.LastTrigger.IsZero() {
		ob.LastTrigger = stamp(tr.LastTrigger)
	}
	owners := 0
	for _, env := range o.scope {
		for _, svc := range env.Services {
			if machineOf(svc) == machine && svc.LogSelectors().Unit == tr.Trigger {
				owners++
			}
		}
	}
	switch {
	case owners == 0:
		ob.State = "unresolved"
		ob.Detail = strings.TrimSpace(ob.Detail + " timer starts " + tr.Trigger + ", which no service registers as its log unit on " + machine)
		gap("installed trigger is not a registered log unit on the machine")
		return
	case owners > 1:
		ob.State = "unresolved"
		ob.Detail = strings.TrimSpace(ob.Detail + " more than one service registers " + tr.Trigger + " on " + machine)
		gap("installed trigger matches more than one registered service")
		return
	}
	ob.Target = tr.Trigger
	ob.Execution = "not_observed"
	if u := o.unit(machine, tr.Trigger); u != nil && t.read(PartUnits) && !o.isStale(u.At) {
		switch u.State {
		case "failed":
			ob.Execution = "failed"
		case "active", "activating", "reloading":
			ob.Execution = "in_progress"
		}
	}
}

// Attention reports whether an observation needs a person to look: something
// observed that differs from what was intended, or that could not be read.
func (ob Observation) Attention() bool {
	switch ob.State {
	case "missing", "replaced", "absent", "unresolved", "unknown", "unit_failed", "unit_inactive", "unit_missing":
		return ob.Lifecycle == "active"
	}
	if ob.Lifecycle == "active" {
		return ob.Availability != "available" || ob.Execution == "failed"
	}
	return ob.Availability == "available"
}
