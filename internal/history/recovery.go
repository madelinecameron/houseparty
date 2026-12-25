package history

import (
	"encoding/json"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// Event is one row of a deploy's recovery timeline. Source and ID together
// name it: the same event read twice is shown once.
type Event struct {
	Time    time.Time `json:"time"`
	Source  string    `json:"source"`
	ID      string    `json:"id"`
	Event   string    `json:"event"`
	Outcome string    `json:"outcome,omitempty"`
	Ref     string    `json:"ref,omitempty"`
}

// Recovery sources.
const (
	SourceLocal    = "local"
	SourcePoppy    = "poppy"
	SourceMailbox  = "mailbox"
	SourceOperator = "operator"
)

// Source says whether one source could be read for a timeline.
type Source struct {
	Name   string `json:"name"`
	State  string `json:"state"`
	Reason string `json:"reason,omitempty"`
}

// Source states.
const (
	Available   = "available"
	Unavailable = "unavailable"
)

// Status is where restoration or repair of the service stands.
type Status struct {
	State string     `json:"state"`
	At    *time.Time `json:"at,omitempty"`
	Ref   string     `json:"ref,omitempty"`
}

// Repair is the permanent fix: the issue and PR linked to the deploy
// and the later deploy that shipped the fix.
type Repair struct {
	Status
	Issue    string `json:"issue,omitempty"`
	PR       string `json:"pr,omitempty"`
	DeployID string `json:"deploy_id,omitempty"`
}

// Timeline is the recovery of one exact deploy. Restoration is the service
// running again, by a rollback or a verified Operator action; Repair is a
// later deploy of a linked fix whose watch passed. Neither follows from the
// other, and an observation is never either.
type Timeline struct {
	DeployID    string   `json:"deploy_id"`
	Project     string   `json:"project"`
	Env         string   `json:"env"`
	Service     string   `json:"service"`
	Restoration Status   `json:"service_restoration"`
	Repair      Repair   `json:"permanent_repair"`
	Sources     []Source `json:"sources"`
	Events      []Event  `json:"events"`
}

// Restoration and repair states.
const (
	StateNotNeeded   = "not_needed"
	StateRestored    = "restored"
	StateNotRestored = "not_restored"
	StatePending     = "pending"
	StateUnknown     = "unknown"
	StateNone        = "none"
	StateVerified    = "verified"
	StateUnverified  = "unverified"
	StateFailed      = "failed"
)

// Work is one Mailbox objective as GET /v1/work returns it.
type Work struct {
	CorrelationID string     `json:"correlationid"`
	CreatedAt     time.Time  `json:"created_at"`
	UpdatedAt     time.Time  `json:"updated_at"`
	Links         []WorkLink `json:"links"`
}

// WorkLink is one native reference of an objective.
type WorkLink struct {
	Kind string `json:"kind"`
	Ref  string `json:"ref"`
}

// OperatorReport is a saved Operator execution report for one action:
// `python3 -m ops.execution_report --action-id <id>`.
type OperatorReport struct {
	Version int             `json:"version"`
	Action  *OperatorAction `json:"action"`
}

// OperatorAction is the report's evidence for one action.
type OperatorAction struct {
	ActionID    string     `json:"action_id"`
	ProblemID   flexString `json:"problem_id"`
	Revision    flexString `json:"revision"`
	Kind        string     `json:"kind"`
	State       string     `json:"state"`
	Transitions []struct {
		Transition  string     `json:"transition"`
		EvidenceRef string     `json:"evidence_ref"`
		EventRef    string     `json:"event_ref"`
		ReceiptAt   *time.Time `json:"receipt_at"`
	} `json:"transitions"`
	Deploy *struct {
		DeployID string `json:"deploy_id"`
		PRURL    string `json:"pr_url"`
	} `json:"deploy"`
	VerifiedStage *struct {
		EvidenceRef string     `json:"evidence_ref"`
		DeployID    string     `json:"deploy_id"`
		At          *time.Time `json:"at"`
		Complete    bool       `json:"complete"`
	} `json:"verified_stage"`
	WorkLinks []struct {
		WorkRef  string `json:"work_ref"`
		PRURL    string `json:"pr_url"`
		DeployID string `json:"deploy_id"`
	} `json:"work_links"`
}

// flexString reads an id the report may carry as a number or a string.
type flexString string

func (f *flexString) UnmarshalJSON(b []byte) error {
	var s string
	if json.Unmarshal(b, &s) == nil {
		*f = flexString(s)
		return nil
	}
	*f = flexString(strings.Trim(string(b), `"`))
	if *f == "null" {
		*f = ""
	}
	return nil
}

// About reports whether a names the deploy id in its work links.
func (a *OperatorAction) About(id string) bool {
	if a == nil {
		return false
	}
	for _, l := range a.WorkLinks {
		if l.DeployID == id {
			return true
		}
	}
	return false
}

// Refs is every work reference the deploy carries.
func (r Record) Refs() []string {
	var out []string
	for _, ref := range append([]string{r.WorkRef, r.PRURL}, r.WorkRefs...) {
		if ref != "" && !contains(out, ref) {
			out = append(out, ref)
		}
	}
	return out
}

// Recovery builds the timeline of target from records (joined, any order),
// the Mailbox objectives linked to it and the Operator actions about it.
// origin names the source each record was read from. Records of other
// services, and Operator evidence about other deploys, are left out.
func Recovery(target Record, records []Record, origin func(Record) string, work []Work, operator []*OperatorAction) Timeline {
	t := Timeline{DeployID: target.ID, Project: target.Project, Env: target.Env, Service: target.Service}
	var ev []Event
	add := func(e Event) { ev = append(ev, e) }

	src := origin(target)
	add(Event{Time: target.Time, Source: src, ID: target.ID, Event: "deploy", Outcome: target.Outcome(), Ref: revisionRef(target)})
	// A rollback at deploy time records whether the redeploy ran, not
	// whether the old revision was healthy after it.
	if target.RolledBackTo != "" && target.Watch == nil {
		outcome := StateFailed
		if target.RolledBack {
			outcome = ResultRolledBack
		}
		add(Event{Time: at(target.RolledBackAt, target.Time), Source: src, ID: target.ID + "/rollback", Event: "rollback", Outcome: outcome, Ref: rollbackRef(target)})
	}
	if w := target.Watch; w != nil {
		switch w.State {
		case WatchDone:
			add(Event{Time: at(w.FinishedAt, target.Time), Source: src, ID: target.ID + "/watch", Event: "watch", Outcome: w.Result, Ref: "deploy " + target.ID})
			if w.Result == ResultRolledBack || w.Result == ResultRollbackFailed {
				// The terminal result decides: a rollback whose old revision
				// is unhealthy too ends rollback_failed with RolledBack set.
				outcome := StateFailed
				if w.Result == ResultRolledBack {
					outcome = StateRestored
				}
				add(Event{Time: at(w.FinishedAt, target.Time), Source: src, ID: target.ID + "/rollback", Event: "rollback", Outcome: outcome, Ref: rollbackRef(target)})
			}
		case WatchUnfinished:
			add(Event{Time: w.Until, Source: src, ID: target.ID + "/watch", Event: "watch", Outcome: WatchUnfinished, Ref: "deploy " + target.ID})
		default:
			add(Event{Time: target.Time, Source: src, ID: target.ID + "/watch", Event: "watch", Outcome: WatchWatching, Ref: "deploy " + target.ID})
		}
	}

	// Same service only, oldest first.
	var prior *Record
	var later []Record
	for _, r := range records {
		if r.ID == target.ID || r.Project != target.Project || r.Env != target.Env || r.Service != target.Service {
			continue
		}
		if r.Time.Before(target.Time) {
			if prior == nil || r.Time.After(prior.Time) {
				p := r
				prior = &p
			}
		} else {
			later = append(later, r)
		}
	}
	sort.SliceStable(later, func(i, j int) bool { return later[i].Time.Before(later[j].Time) })
	if prior != nil {
		add(Event{Time: prior.Time, Source: origin(*prior), ID: prior.ID, Event: "prior attempt", Outcome: summary(*prior), Ref: changeRef(*prior, target)})
	}

	// Links to the fix: Mailbox objectives and Operator work links. The
	// target's own refs name the change that was deployed, not its fix.
	own := target.Refs()
	var linked []string
	link := func(ref string) {
		if ref != "" && !contains(linked, ref) {
			linked = append(linked, ref)
		}
	}
	for _, w := range work {
		for _, l := range w.Links {
			if l.Kind != "work_ref" {
				continue
			}
			link(l.Ref)
			add(Event{Time: w.CreatedAt, Source: SourceMailbox, ID: w.CorrelationID + " " + l.Ref, Event: refKind(l.Ref), Outcome: "linked", Ref: l.Ref})
		}
	}
	fixIDs := map[string]bool{}
	restoredBy := ""
	var restoredAt *time.Time
	for _, a := range operator {
		if !a.About(target.ID) {
			continue
		}
		first := time.Time{}
		for _, tr := range a.Transitions {
			if tr.ReceiptAt != nil && (first.IsZero() || tr.ReceiptAt.Before(first)) {
				first = *tr.ReceiptAt
			}
		}
		add(Event{Time: first, Source: SourceOperator, ID: a.ActionID + "/problem", Event: "operator problem", Outcome: a.State,
			Ref: "problem " + string(a.ProblemID) + " revision " + string(a.Revision)})
		for _, tr := range a.Transitions {
			ref := tr.EvidenceRef
			if ref == "" {
				ref = tr.EventRef
			}
			add(Event{Time: at(tr.ReceiptAt, first), Source: SourceOperator, ID: a.ActionID + "/" + tr.Transition, Event: "operator " + tr.Transition, Outcome: tr.Transition, Ref: ref})
		}
		if v := a.VerifiedStage; v != nil {
			outcome := "incomplete"
			if v.Complete {
				outcome = StateVerified
			}
			add(Event{Time: at(v.At, first), Source: SourceOperator, ID: a.ActionID + "/verified_stage", Event: "operator check", Outcome: outcome, Ref: v.EvidenceRef})
		}
		for _, l := range a.WorkLinks {
			link(l.WorkRef)
			link(l.PRURL)
		}
		if a.Deploy != nil {
			fixIDs[a.Deploy.DeployID] = true
			link(a.Deploy.PRURL)
		}
		// Only a verified playbook run restores the service; a ticket's
		// result is a repair, and its observations are neither.
		if a.Kind == "playbook" && a.State == "succeeded" && restoredBy == "" {
			restoredBy = "operator " + a.ActionID
			for _, tr := range a.Transitions {
				if tr.Transition == StateVerified && tr.ReceiptAt != nil {
					restoredAt = tr.ReceiptAt
				}
			}
		}
	}

	// The fix is the later deploy the Operator names; otherwise the latest
	// linked deploy whose watch passed, else the latest linked one. Other
	// linked deploys are fix attempts.
	fix := -1
	var attempts []int
	for i, r := range later {
		if fixIDs[r.ID] || shares(r.Refs(), linked, own) {
			attempts = append(attempts, i)
		}
	}
	for _, i := range attempts {
		if fixIDs[later[i].ID] {
			fix = i
		}
	}
	if fix < 0 {
		for _, i := range attempts {
			if fix < 0 || passed(later[i]) || !passed(later[fix]) {
				fix = i
			}
		}
	}
	for i, r := range later {
		event := "superseding deploy"
		switch {
		case i == fix:
			event = "fix deploy"
		case slices.Contains(attempts, i):
			event = "fix attempt"
		}
		add(Event{Time: r.Time, Source: origin(r), ID: r.ID, Event: event, Outcome: summary(r), Ref: revisionRef(r)})
	}
	var fixed *Record
	if fix >= 0 {
		fixed = &later[fix]
	}

	t.Restoration = restoration(target)
	if restoredBy != "" && t.Restoration.State != StateRestored && t.Restoration.State != StateNotNeeded {
		t.Restoration = Status{State: StateRestored, At: restoredAt, Ref: restoredBy}
	}
	t.Repair = repair(fixed, linked, own)
	t.Events = dedupe(ev)
	return t
}

// restoration follows the watch's terminal result when there is one. A
// rollback at deploy time does not record whether the old revision was
// healthy, so it leaves restoration unknown.
func restoration(r Record) Status {
	if w := r.Watch; w != nil {
		switch w.State {
		case WatchWatching:
			return Status{State: StatePending}
		case WatchUnfinished:
			return Status{State: StateUnknown}
		}
		switch w.Result {
		case ResultPassed:
			return Status{State: StateNotNeeded}
		case ResultRolledBack:
			return Status{State: StateRestored, At: w.FinishedAt, Ref: rollbackRef(r)}
		case ResultInconclusive:
			return Status{State: StateUnknown}
		}
		return Status{State: StateNotRestored}
	}
	switch {
	case r.RolledBack:
		return Status{State: StateUnknown, Ref: rollbackRef(r) + "; health after it not recorded"}
	case !r.OK:
		return Status{State: StateNotRestored}
	}
	return Status{State: StateNotNeeded}
}

func rollbackRef(r Record) string {
	if r.RolledBackTo == "" {
		return "deploy " + r.ID
	}
	return "rolled back to " + short(r.RolledBackTo)
}

func passed(r Record) bool {
	return r.OK && r.Watch != nil && r.Watch.State == WatchDone && r.Watch.Result == ResultPassed
}

// repair names the issue from any linked ref, but the PR only from
// the fix or a link the failed deploy does not carry: its own PR caused it.
func repair(fix *Record, linked, own []string) Repair {
	var rep Repair
	for _, ref := range linked {
		switch refKind(ref) {
		case "issue":
			if rep.Issue == "" {
				rep.Issue = ref
			}
		case "pull request":
			if rep.PR == "" && !contains(own, ref) {
				rep.PR = ref
			}
		}
	}
	if fix == nil {
		rep.State = StateNone
		return rep
	}
	rep.DeployID, rep.Ref = fix.ID, "deploy "+fix.ID
	if fix.PRURL != "" {
		rep.PR = fix.PRURL
	}
	switch {
	case fix.Failed():
		rep.State = StateFailed
	case passed(*fix):
		rep.State, rep.At = StateVerified, fix.Watch.FinishedAt
	default:
		rep.State = StateUnverified
	}
	return rep
}

// summary is a deploy's outcome and, when it was watched, the watch's.
func summary(r Record) string {
	s := r.Outcome()
	if w := r.Watch; w != nil {
		if w.State == WatchDone {
			s += ", watch " + w.Result
		} else {
			s += ", watch " + w.State
		}
	}
	return s
}

func revisionRef(r Record) string {
	if r.Revision == "" {
		return "deploy " + r.ID
	}
	return "revision " + short(r.Revision)
}

// changeRef is what changed since the prior attempt. Commits count from the
// last good revision, which is named when it is not the prior attempt's.
func changeRef(prior, r Record) string {
	if prior.Revision == "" || r.Revision == "" {
		return "deploy " + prior.ID
	}
	s := "revision " + short(prior.Revision) + " -> " + short(r.Revision)
	if len(r.Commits) > 0 && r.PreviousRevision != "" {
		s += ", " + strconv.Itoa(len(r.Commits)) + " commits"
		if r.PreviousRevision != prior.Revision {
			s += " since last good " + short(r.PreviousRevision)
		}
	}
	return s
}

func short(rev string) string {
	if len(rev) > 7 {
		return rev[:7]
	}
	return rev
}

func refKind(ref string) string {
	switch {
	case strings.Contains(ref, "/issues/"):
		return "issue"
	case strings.Contains(ref, "/pull/"):
		return "pull request"
	}
	return "work ref"
}

// shares reports whether refs holds one of linked that is not in own.
func shares(refs, linked, own []string) bool {
	for _, ref := range refs {
		if contains(linked, ref) && !contains(own, ref) {
			return true
		}
	}
	return false
}

func at(t *time.Time, fallback time.Time) time.Time {
	if t != nil {
		return *t
	}
	return fallback
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// dedupe keeps the first of each source and id, then sorts by time and id.
func dedupe(ev []Event) []Event {
	seen := map[string]bool{}
	out := []Event{}
	for _, e := range ev {
		key := e.Source + "\x00" + e.ID
		if seen[key] {
			continue
		}
		seen[key] = true
		out = append(out, e)
	}
	sort.SliceStable(out, func(i, j int) bool {
		if !out[i].Time.Equal(out[j].Time) {
			return out[i].Time.Before(out[j].Time)
		}
		if out[i].ID != out[j].ID {
			return out[i].ID < out[j].ID
		}
		return out[i].Source < out[j].Source
	})
	return out
}
