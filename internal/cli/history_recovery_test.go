package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/madelinecameron/houseparty/internal/history"
)

// The recovery fixtures: acme/prod/web deploys d1 at 09:00, its watch ends
// at 09:10, and the fix d3 ships at 10:30. Mailbox and Operator data come
// from testdata/recovery.
var (
	recBase  = time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC)
	revA     = strings.Repeat("a", 40)
	revB     = strings.Repeat("b", 40)
	revC     = strings.Repeat("c", 40)
	issueURL = "https://github.com/acme/web/issues/41"
	causePR  = "https://github.com/acme/web/pull/42"
	fixPR    = "https://github.com/acme/web/pull/43"
)

const (
	priorID  = "d100000000000000"
	targetID = "d100000000000001"
	fixID    = "d100000000000003"
)

func webDeploy(id string, at time.Time, rev string) history.Record {
	return history.Record{ID: id, Time: at, Project: "acme", Env: "prod", Service: "web", OK: true, Revision: rev,
		Watch: &history.Watch{State: history.WatchWatching, Until: at.Add(10 * time.Minute)}}
}

func watchOf(d history.Record, at time.Time, result, rolledBackTo string) history.Record {
	return history.Record{ID: d.ID + "w", Kind: history.KindWatch, DeployID: d.ID, Time: at,
		Project: d.Project, Env: d.Env, Service: d.Service, Result: result, RolledBackTo: rolledBackTo}
}

func recoveryRecords(result, rolledBackTo string) []history.Record {
	prior := webDeploy(priorID, recBase.Add(-24*time.Hour), revA)
	target := webDeploy(targetID, recBase, revB)
	target.PreviousRevision, target.Commits = revA, []string{revB, "bb"}
	target.WorkRef, target.PRURL = issueURL, causePR
	return []history.Record{prior, watchOf(prior, prior.Time.Add(10*time.Minute), history.ResultPassed, ""),
		target, watchOf(target, recBase.Add(10*time.Minute), result, rolledBackTo)}
}

func fixDeploy() []history.Record {
	fix := webDeploy(fixID, recBase.Add(90*time.Minute), revC)
	fix.WorkRef, fix.PRURL = issueURL, fixPR
	return []history.Record{fix, watchOf(fix, fix.Time.Add(10*time.Minute), history.ResultPassed, "")}
}

func recoveryWork(t *testing.T) func(string, string) ([]history.Work, error) {
	t.Helper()
	data, err := os.ReadFile(filepath.Join("testdata", "recovery", "mailbox_work_assumed.json"))
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		Work []history.Work `json:"work"`
	}
	if err := json.Unmarshal(data, &out); err != nil {
		t.Fatal(err)
	}
	return func(kind, ref string) ([]history.Work, error) {
		if kind != "work_ref" {
			t.Errorf("FindWork kind = %q", kind)
		}
		if ref == issueURL || ref == causePR || ref == fixPR {
			return out.Work, nil
		}
		return nil, nil
	}
}

func operatorFixture(name string) string { return filepath.Join("testdata", "recovery", name) }

func timeline(t *testing.T, ctx *Context, args ...string) history.Timeline {
	t.Helper()
	ctx.JSON = true
	out := ctx.Out.(interface {
		Reset()
		Bytes() []byte
	})
	out.Reset()
	if err := runHistory(ctx, append([]string{"acme/prod/web", "--recovery", targetID}, args...)); err != nil {
		t.Fatal(err)
	}
	var tl history.Timeline
	if err := json.Unmarshal(out.Bytes(), &tl); err != nil {
		t.Fatalf("%v: %s", err, out.Bytes())
	}
	return tl
}

func eventKeys(tl history.Timeline) []string {
	var keys []string
	for _, e := range tl.Events {
		keys = append(keys, e.Source+" "+e.Event+" "+e.Outcome)
	}
	return keys
}

func hasEvent(tl history.Timeline, key string) bool {
	for _, k := range eventKeys(tl) {
		if k == key {
			return true
		}
	}
	return false
}

func sourceState(tl history.Timeline, name string) history.Source {
	for _, s := range tl.Sources {
		if s.Name == name {
			return s
		}
	}
	return history.Source{}
}

// localAndFleet runs check once on a context reading records from this
// machine's log and once from Poppy, which returns them already joined.
func localAndFleet(t *testing.T, records []history.Record, check func(t *testing.T, ctx *Context, src string)) {
	for _, fleet := range []bool{false, true} {
		src := history.SourceLocal
		var ctx *Context
		if fleet {
			src = history.SourcePoppy
			ctx, _ = historyCtx(t)
			ctx.FleetDeploys = func(time.Duration) ([]history.Record, error) {
				return history.Join(records, recBase.Add(3*time.Hour)), nil
			}
		} else {
			ctx, _ = historyCtx(t, records...)
		}
		ctx.FindWork = recoveryWork(t)
		t.Run(src, func(t *testing.T) { check(t, ctx, src) })
	}
}

func TestRecoveryRestoredServiceWithAnOpenIssueLocalAndFleet(t *testing.T) {
	localAndFleet(t, recoveryRecords(history.ResultRolledBack, revA), func(t *testing.T, ctx *Context, src string) {
		tl := timeline(t, ctx)
		if tl.Restoration.State != history.StateRestored || tl.Restoration.Ref != "rolled back to aaaaaaa" {
			t.Errorf("restoration = %+v", tl.Restoration)
		}
		// The issue is open and the only PR is the one that was deployed.
		if tl.Repair.State != history.StateNone || tl.Repair.Issue != issueURL || tl.Repair.PR != "" || tl.Repair.DeployID != "" {
			t.Errorf("repair = %+v", tl.Repair)
		}
		for _, key := range []string{src + " deploy ok", src + " watch rolled_back", src + " rollback restored",
			src + " prior attempt ok, watch passed", "mailbox issue linked", "mailbox pull request linked"} {
			if !hasEvent(tl, key) {
				t.Errorf("missing %q in %v", key, eventKeys(tl))
			}
		}
		if s := sourceState(tl, history.SourcePoppy); s.State != map[bool]string{true: history.Available, false: history.Unavailable}[src == history.SourcePoppy] {
			t.Errorf("poppy = %+v", s)
		}
		if s := sourceState(tl, history.SourceOperator); s.State != history.Unavailable {
			t.Errorf("operator = %+v", s)
		}
		for _, e := range tl.Events {
			if e.Event == "prior attempt" && e.Ref != "revision aaaaaaa -> bbbbbbb, 2 commits" {
				t.Errorf("change since the prior attempt = %q", e.Ref)
			}
		}
	})
}

func TestRecoveryFailedRollbackWithAnObservationOnly(t *testing.T) {
	localAndFleet(t, recoveryRecords(history.ResultRollbackFailed, ""), func(t *testing.T, ctx *Context, src string) {
		tl := timeline(t, ctx, "--operator", operatorFixture("operator_observation_assumed.json"))
		if tl.Restoration.State != history.StateNotRestored {
			t.Errorf("an observation restored the service: %+v", tl.Restoration)
		}
		if tl.Repair.State != history.StateNone {
			t.Errorf("repair = %+v", tl.Repair)
		}
		for _, key := range []string{src + " watch rollback_failed", src + " rollback failed", "operator operator problem unknown", "operator operator observed observed"} {
			if !hasEvent(tl, key) {
				t.Errorf("missing %q in %v", key, eventKeys(tl))
			}
		}
		for _, e := range tl.Events {
			if e.Ref == "" {
				t.Errorf("event without evidence: %+v", e)
			}
			if e.Event == "rollback" && e.Ref != "deploy "+targetID {
				t.Errorf("a rollback that never ran points at %q", e.Ref)
			}
			if e.Event == "operator problem" && e.Ref != "problem 482 revision 1" {
				t.Errorf("problem ref = %q", e.Ref)
			}
			if e.Event == "operator observed" && e.Ref != "ops:observation/9001" {
				t.Errorf("observation receipt ref = %q", e.Ref)
			}
		}
	})
}

func TestRecoveryVerifiedRestoreAndLinkedFix(t *testing.T) {
	localAndFleet(t, append(recoveryRecords(history.ResultRollbackFailed, ""), fixDeploy()...), func(t *testing.T, ctx *Context, src string) {
		tl := timeline(t, ctx, "--operator", operatorFixture("operator_verified_assumed.json"))
		restoredAt := recBase.Add(40 * time.Minute)
		if tl.Restoration.State != history.StateRestored || tl.Restoration.Ref != "operator operator:482/2" ||
			tl.Restoration.At == nil || !tl.Restoration.At.Equal(restoredAt) {
			t.Errorf("restoration = %+v", tl.Restoration)
		}
		if tl.Repair.State != history.StateVerified || tl.Repair.DeployID != fixID || tl.Repair.PR != fixPR || tl.Repair.Issue != issueURL ||
			tl.Repair.At == nil || !tl.Repair.At.Equal(recBase.Add(100*time.Minute)) {
			t.Errorf("repair = %+v", tl.Repair)
		}
		if !hasEvent(tl, src+" fix deploy ok, watch passed") || !hasEvent(tl, "operator operator verified verified") {
			t.Errorf("events = %v", eventKeys(tl))
		}
	})
}

func TestRecoveryRollbackToAnUnhealthyRevisionIsNotARestore(t *testing.T) {
	// The watch rolled back, then the old revision failed its health check:
	// rolled_back_to is set and the result is rollback_failed.
	ctx, _ := historyCtx(t, recoveryRecords(history.ResultRollbackFailed, revA)...)
	tl := timeline(t, ctx)
	if tl.Restoration.State != history.StateNotRestored {
		t.Errorf("restoration = %+v", tl.Restoration)
	}
	if !hasEvent(tl, "local rollback failed") || hasEvent(tl, "local rollback restored") {
		t.Errorf("events = %v", eventKeys(tl))
	}
}

func TestRecoveryDeployTimeRollback(t *testing.T) {
	for _, c := range []struct {
		name       string
		rolledBack bool
		outcome    string
		state      string
	}{
		{"redeployed", true, history.ResultRolledBack, history.StateUnknown},
		{"redeploy failed", false, history.StateFailed, history.StateNotRestored},
	} {
		t.Run(c.name, func(t *testing.T) {
			target := webDeploy(targetID, recBase, "")
			target.Watch, target.OK = nil, false
			target.RolledBackTo, target.RolledBack = revA, c.rolledBack
			if c.rolledBack {
				at := recBase.Add(2 * time.Minute)
				target.RolledBackAt = &at
			}
			ctx, _ := historyCtx(t, target)
			tl := timeline(t, ctx)
			if tl.Restoration.State != c.state {
				t.Errorf("restoration = %+v", tl.Restoration)
			}
			if !hasEvent(tl, "local rollback "+c.outcome) {
				t.Errorf("events = %v", eventKeys(tl))
			}
		})
	}
}

func TestRecoveryPrefersTheFixThatPassed(t *testing.T) {
	failed := webDeploy("d100000000000002", recBase.Add(60*time.Minute), revC)
	failed.PRURL = fixPR
	passing := fixDeploy()
	ctx, _ := historyCtx(t, append(append(recoveryRecords(history.ResultRollbackFailed, ""),
		failed, watchOf(failed, failed.Time.Add(10*time.Minute), history.ResultFailed, "")), passing...)...)
	ctx.FindWork = recoveryWork(t)
	// The Operator names the passing retry as the fixing deploy.
	tl := timeline(t, ctx, "--operator", operatorFixture("operator_verified_assumed.json"))
	if tl.Repair.State != history.StateVerified || tl.Repair.DeployID != fixID {
		t.Errorf("repair = %+v", tl.Repair)
	}
	if !hasEvent(tl, "local fix attempt ok, watch failed") || !hasEvent(tl, "local fix deploy ok, watch passed") {
		t.Errorf("events = %v", eventKeys(tl))
	}

	// Without the Operator naming a deploy, the passing linked one wins too.
	ctx.FindWork = func(string, string) ([]history.Work, error) {
		return []history.Work{{CorrelationID: "work:x", Links: []history.WorkLink{{Kind: "work_ref", Ref: fixPR}}}}, nil
	}
	tl = timeline(t, ctx)
	if tl.Repair.State != history.StateVerified || tl.Repair.DeployID != fixID || tl.Repair.PR != fixPR {
		t.Errorf("repair without Operator = %+v", tl.Repair)
	}
}

func TestRecoveryCountsCommitsFromTheLastGoodRevision(t *testing.T) {
	records := recoveryRecords(history.ResultRolledBack, revA)
	// An attempt at revC was rolled back between the last good deploy and
	// the target, so the target still ships 2 commits since revA.
	between := webDeploy("d0ffffffffffffff", recBase.Add(-time.Hour), revC)
	ctx, _ := historyCtx(t, append(records, between, watchOf(between, between.Time.Add(10*time.Minute), history.ResultRolledBack, revA))...)
	tl := timeline(t, ctx)
	for _, e := range tl.Events {
		if e.Event == "prior attempt" && e.Ref != "revision ccccccc -> bbbbbbb, 2 commits since last good aaaaaaa" {
			t.Errorf("change since the prior attempt = %q", e.Ref)
		}
	}
}

func TestRecoveryDelayedAndDuplicateEvents(t *testing.T) {
	records := recoveryRecords(history.ResultRollbackFailed, "")
	// The watch result is written after a later deploy, and the target is
	// both in the fleet and in this machine's log.
	late := records[3]
	records = append(records[:3], fixDeploy()...)
	records = append(records, late)
	ctx, _ := historyCtx(t, records...)
	ctx.FleetDeploys = func(time.Duration) ([]history.Record, error) { return records, nil }
	ctx.FindWork = recoveryWork(t) // the issue, cause PR and fix PR all return the same objective
	tl := timeline(t, ctx, "--operator", operatorFixture("operator_verified_assumed.json"))

	seen := map[string]int{}
	for i, e := range tl.Events {
		seen[e.Source+" "+e.ID]++
		if i > 0 {
			p := tl.Events[i-1]
			if e.Time.Before(p.Time) || (e.Time.Equal(p.Time) && e.ID < p.ID) {
				t.Errorf("event %d out of order: %+v after %+v", i, e, p)
			}
		}
	}
	for k, n := range seen {
		if n != 1 {
			t.Errorf("%s shown %d times", k, n)
		}
	}
	if !hasEvent(tl, "local watch rollback_failed") {
		t.Errorf("the delayed watch result is missing: %v", eventKeys(tl))
	}
	if n := seen["mailbox work:7d0c5e2a-1111-4c3b-9f00-000000000001 "+issueURL]; n != 1 {
		t.Errorf("issue link shown %d times", n)
	}
}

func TestRecoverySupersedingDeployIsNotARecovery(t *testing.T) {
	later := webDeploy("d100000000000002", recBase.Add(30*time.Minute), revC)
	ctx, _ := historyCtx(t, append(recoveryRecords(history.ResultRollbackFailed, ""),
		later, watchOf(later, later.Time.Add(10*time.Minute), history.ResultPassed, ""))...)
	ctx.FindWork = recoveryWork(t)
	tl := timeline(t, ctx)

	if tl.Restoration.State != history.StateNotRestored || tl.Repair.State != history.StateNone {
		t.Errorf("a passing superseding deploy counted: %+v %+v", tl.Restoration, tl.Repair)
	}
	if !hasEvent(tl, "local superseding deploy ok, watch passed") {
		t.Errorf("events = %v", eventKeys(tl))
	}
}

func TestRecoveryIgnoresOtherServices(t *testing.T) {
	records := recoveryRecords(history.ResultRollbackFailed, "")
	// A rolled-back watch for the same deploy id but another service, and
	// the fix PR deployed to another service under the id the Operator names.
	stray := records[3]
	stray.ID, stray.Service, stray.Result, stray.RolledBackTo = "stray", "api", history.ResultRolledBack, revA
	other := fixDeploy()
	other[0].Service, other[1].Service = "api", "api"
	ctx, _ := historyCtx(t, append(append(records, stray), other...)...)
	ctx.FindWork = recoveryWork(t)
	tl := timeline(t, ctx, "--operator", operatorFixture("operator_verified_assumed.json"))

	if tl.Restoration.Ref != "operator operator:482/2" {
		t.Errorf("another service's rollback counted: %+v", tl.Restoration)
	}
	if tl.Repair.State != history.StateNone || tl.Repair.DeployID != "" {
		t.Errorf("another service's deploy counted as the fix: %+v", tl.Repair)
	}
	for _, e := range tl.Events {
		if e.ID == fixID {
			t.Errorf("event from another service: %+v", e)
		}
	}
}

func TestRecoveryMissingSourcesAreUnavailable(t *testing.T) {
	ctx, out := historyCtx(t, recoveryRecords(history.ResultRollbackFailed, "")...)
	ctx.Err = &bytes.Buffer{}
	ctx.FleetDeploys = func(time.Duration) ([]history.Record, error) {
		return nil, errors.New("poppy deploys: hub unreachable")
	}
	tl := timeline(t, ctx, "--operator", filepath.Join(t.TempDir(), "missing.json"))
	for name, reason := range map[string]string{
		history.SourcePoppy: "hub unreachable", history.SourceMailbox: "not configured", history.SourceOperator: "missing.json",
	} {
		if s := sourceState(tl, name); s.State != history.Unavailable || !strings.Contains(s.Reason, reason) {
			t.Errorf("%s = %+v", name, s)
		}
	}

	ctx.FindWork = func(string, string) ([]history.Work, error) {
		return nil, errors.New("mailbox: 503 Service Unavailable")
	}
	tl = timeline(t, ctx, "--local")
	if s := sourceState(tl, history.SourceMailbox); s.State != history.Unavailable || !strings.Contains(s.Reason, "503") {
		t.Errorf("mailbox = %+v", s)
	}
	if s := sourceState(tl, history.SourcePoppy); s.State != history.Unavailable || s.Reason != "--local" {
		t.Errorf("poppy = %+v", s)
	}
	if hasEvent(tl, "mailbox issue linked") {
		t.Errorf("events from an unavailable source: %v", eventKeys(tl))
	}

	ctx.JSON = false
	out.Reset()
	if err := runHistory(ctx, []string{"acme/prod/web", "--recovery", targetID}); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"service restoration: not restored", "permanent repair: none", "mailbox: unavailable (mailbox: 503", "operator: unavailable (no --operator report)", "WHEN", "EVIDENCE"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("table missing %q:\n%s", want, out)
		}
	}
}

func TestRecoveryNeedsAnExactDeployOfAnExactService(t *testing.T) {
	ctx, _ := historyCtx(t, recoveryRecords(history.ResultRollbackFailed, "")...)
	for _, args := range [][]string{
		{"acme/prod", "--recovery", targetID},
		{"acme/prod/api", "--recovery", targetID},
		{"acme/prod/web", "--recovery", "d1000000"},
		{"acme/prod/web", "--operator", "x.json"},
		{"acme/prod/web", "--recovery", priorID, "--failed"},
	} {
		if err := runHistory(ctx, args); err == nil {
			t.Errorf("%q: want an error", args)
		}
	}
}

func TestHistoryWithoutRecoveryIsUnchanged(t *testing.T) {
	ctx, out := historyCtx(t, append(recoveryRecords(history.ResultRollbackFailed, ""), fixDeploy()...)...)
	ctx.FindWork = func(string, string) ([]history.Work, error) {
		t.Error("history without --recovery asked Mailbox")
		return nil, nil
	}
	ctx.JSON = true
	if err := runHistory(ctx, []string{"acme/prod/web"}); err != nil {
		t.Fatal(err)
	}
	var got []history.Record
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("history --json is no longer an array of records: %v", err)
	}
	if len(got) != 3 || got[0].ID != fixID || got[1].ID != targetID || got[1].Watch.Result != history.ResultRollbackFailed {
		t.Errorf("records = %+v", got)
	}
	ctx.JSON = false
	out.Reset()
	if err := runHistory(ctx, []string{"acme/prod/web"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "WHEN") || !strings.Contains(out.String(), "watch: rollback failed") || strings.Contains(out.String(), "restoration") {
		t.Errorf("table:\n%s", out)
	}
}

func TestRecoveryKeepsTheFailedWatchAndShowsTheLaterFixSeparately(t *testing.T) {
	records := recoveryRecords(history.ResultRollbackFailed, "")
	target := records[2]
	records = append(records, fixDeploy()...)
	// A later "passed" for the failed deploy arrives after the fix.
	records = append(records, history.Record{ID: targetID + "x", Kind: history.KindWatch, DeployID: targetID,
		Time: recBase.Add(2 * time.Hour), Project: target.Project, Env: target.Env, Service: target.Service,
		Result: history.ResultPassed})
	localAndFleet(t, records, func(t *testing.T, ctx *Context, src string) {
		tl := timeline(t, ctx, "--operator", operatorFixture("operator_verified_assumed.json"))
		// The later recovery is its own evidence (the operator's), not the failed watch's.
		if tl.Restoration.State != history.StateRestored || !strings.HasPrefix(tl.Restoration.Ref, "operator") {
			t.Errorf("restoration = %+v", tl.Restoration)
		}
		for _, key := range []string{src + " watch rollback_failed", src + " deploy ok"} {
			if !hasEvent(tl, key) {
				t.Errorf("missing %q in %v", key, eventKeys(tl))
			}
		}
		for _, e := range tl.Events {
			if e.ID == targetID+"/watch" && e.Outcome != history.ResultRollbackFailed {
				t.Errorf("target watch = %+v", e)
			}
		}
		if tl.Repair.DeployID != fixID {
			t.Errorf("repair = %+v, want the later fix %s shown on its own", tl.Repair, fixID)
		}
	})
}

func TestRecoveryKeepsTheEarlierWatchWhenFleetHoldsTheLateSnapshot(t *testing.T) {
	records := recoveryRecords(history.ResultRollbackFailed, "")
	target := records[2]
	late := history.Join([]history.Record{target, watchOf(target, recBase.Add(2*time.Hour), history.ResultPassed, "")}, recBase.Add(3*time.Hour))
	ctx, _ := historyCtx(t, records...)
	ctx.FleetDeploys = func(time.Duration) ([]history.Record, error) { return late, nil }
	ctx.FindWork = recoveryWork(t)
	tl := timeline(t, ctx)
	if tl.Restoration.State == history.StateNotNeeded || tl.Restoration.State == history.StateRestored {
		t.Errorf("restoration = %+v", tl.Restoration)
	}
	for _, e := range tl.Events {
		if e.ID == targetID+"/watch" && e.Outcome != history.ResultRollbackFailed {
			t.Errorf("target watch = %+v", e)
		}
	}
}
