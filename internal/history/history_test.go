package history

import (
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAppendThenReadRoundTrips(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "deploys.jsonl")
	at := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	want := []Record{
		{Time: at, Project: "acme", Env: "prod", Service: "web", Method: "compose", OK: true, Duration: 3 * time.Second},
		{Time: at.Add(time.Minute), Project: "acme", Env: "prod", Service: "worker", Method: "render", Error: "exit status 1"},
	}
	for _, r := range want {
		if err := Append(path, r); err != nil {
			t.Fatal(err)
		}
	}
	got, skipped, err := Read(path)
	if err != nil || skipped != 0 {
		t.Fatalf("read: %v, skipped %d", err, skipped)
	}
	if len(got) != 2 || got[1].Error != "exit status 1" || !got[0].Time.Equal(at) || got[0].Duration != 3*time.Second {
		t.Errorf("round trip lost data: %+v", got)
	}
}

func TestReadMissingLogIsEmpty(t *testing.T) {
	got, _, err := Read(filepath.Join(t.TempDir(), "none.jsonl"))
	if err != nil || len(got) != 0 {
		t.Fatalf("got %v, %v", got, err)
	}
}

func TestReadSkipsATornLine(t *testing.T) {
	path := filepath.Join(t.TempDir(), "deploys.jsonl")
	data := `{"project":"a","ok":true}` + "\n" + `{"project":"b",` + "\n" + `{"project":"c","ok":true}` + "\n"
	if err := os.WriteFile(path, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	got, skipped, err := Read(path)
	if err != nil || skipped != 1 || len(got) != 2 || got[1].Project != "c" {
		t.Fatalf("got %+v, skipped %d, err %v", got, skipped, err)
	}
}

func TestFilter(t *testing.T) {
	at := time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)
	r := Record{Time: at, Project: "acme", Env: "prod", Service: "web", OK: true}
	cases := []struct {
		f    Filter
		want bool
	}{
		{Filter{}, true},
		{Filter{Project: "acme", Env: "prod", Service: "web"}, true},
		{Filter{Project: "globex"}, false},
		{Filter{Env: "dev"}, false},
		{Filter{Service: "worker"}, false},
		{Filter{Since: at.Add(time.Hour)}, false},
		{Filter{Since: at.Add(-time.Hour)}, true},
		{Filter{FailedOnly: true}, false},
	}
	for i, c := range cases {
		if got := c.f.Match(r); got != c.want {
			t.Errorf("case %d: %+v matched %v, want %v", i, c.f, got, c.want)
		}
	}
}

func TestJoinAttachesWatchResults(t *testing.T) {
	at := time.Date(2026, 11, 28, 12, 0, 0, 0, time.UTC)
	watching := func(id string, until time.Time) Record {
		return Record{ID: id, OK: true, Watch: &Watch{State: WatchWatching, Until: until}}
	}
	recs := []Record{
		{ID: "plain", OK: true},
		watching("passed", at.Add(-time.Hour)),
		{ID: "w1", Kind: KindWatch, DeployID: "passed", Result: ResultPassed},
		watching("rolled", at.Add(-time.Hour)),
		{ID: "w2", Kind: KindWatch, DeployID: "rolled", Result: ResultRolledBack, Reason: "3 failed probes"},
		watching("lost", at.Add(-time.Minute)),
		watching("running", at.Add(time.Minute)),
	}
	got := Join(recs, at)
	if len(got) != 5 {
		t.Fatalf("joined = %+v; watch records must be folded into their deploys", got)
	}
	byID := map[string]Record{}
	for _, r := range got {
		byID[r.ID] = r
	}
	checks := []struct {
		id, state, result string
		failed            bool
	}{
		{"passed", WatchDone, ResultPassed, false},
		{"rolled", WatchDone, ResultRolledBack, true},
		{"lost", WatchUnfinished, "", true},
		{"running", WatchWatching, "", false},
	}
	for _, c := range checks {
		r := byID[c.id]
		if r.Watch.State != c.state || r.Watch.Result != c.result || r.Failed() != c.failed {
			t.Errorf("%s: watch %+v failed=%v", c.id, r.Watch, r.Failed())
		}
	}
	if byID["plain"].Watch != nil || byID["plain"].Failed() {
		t.Errorf("plain = %+v", byID["plain"])
	}
	if recs[1].Watch.State != WatchWatching {
		t.Errorf("Join must not change its input")
	}
}

func TestWatchRecordIDDiffersFromItsDeploy(t *testing.T) {
	r := Record{Time: time.Unix(1, 0), Project: "p", Env: "e", Service: "s"}
	w := r
	w.Kind = KindWatch
	if NewID(r) == NewID(w) {
		t.Errorf("a watch record must not share its deploy's id")
	}
}

func TestJoinPreservesFirstResultAndOriginalAttempt(t *testing.T) {
	start := time.Date(2030, 1, 7, 12, 0, 0, 0, time.UTC)
	deploy := Record{
		ID: "first", Project: "example-ops", Env: "prod", Service: "fixture",
		Time: start, OK: true, Watch: &Watch{State: WatchWatching, Until: start.Add(15 * time.Minute)},
	}
	second := deploy
	second.ID = "second"
	second.Time = start.Add(time.Minute)

	failed := deploy
	failed.Kind, failed.DeployID, failed.ID = KindWatch, deploy.ID, "watch-old"
	failed.Result, failed.Time = ResultFailed, start.Add(time.Minute)
	complete := failed
	complete.ID, complete.Result, complete.Time = "watch-new", ResultRollbackFailed, start.Add(2*time.Minute)
	complete.RolledBackTo = "last-good"
	wrong := complete
	wrong.Service, wrong.Result, wrong.Time = "other-service", ResultPassed, start.Add(5*time.Minute)

	got := Join([]Record{deploy, second, complete, failed, wrong}, start.Add(20*time.Minute))
	if len(got) != 2 || got[0].ID != "first" || got[0].Watch.Result != ResultFailed ||
		got[0].Watch.RolledBackTo != "" || got[0].Watch.FinishedAt == nil ||
		!got[0].Watch.FinishedAt.Equal(failed.Time) {
		t.Fatalf("first attempt = %+v", got)
	}
	if got[1].ID != "second" || got[1].Watch.State != WatchUnfinished || got[1].Watch.Result != "" {
		t.Fatalf("second attempt = %+v", got[1])
	}
}

func TestJoinMarksARevertedDeployRolledBackEvenWhenTheOldRevisionIsUnhealthy(t *testing.T) {
	at := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	dep := Record{ID: "d1", Time: at, Project: "p", Env: "e", Service: "s", OK: true,
		Watch: &Watch{State: WatchWatching, Until: at.Add(time.Hour)}}
	for _, tc := range []struct {
		result, to string
		want       bool
	}{
		{ResultRolledBack, "aaa", true},
		{ResultRollbackFailed, "aaa", true}, // reverted, then unhealthy
		{ResultRollbackFailed, "", false},   // the revert itself failed
		{ResultFailed, "", false},
	} {
		w := Record{Kind: KindWatch, DeployID: "d1", Time: at.Add(time.Minute), Project: "p", Env: "e", Service: "s",
			Result: tc.result, RolledBackTo: tc.to}
		got := JoinWatch(dep, w)
		if got.RolledBack != tc.want || (got.RolledBackAt != nil) != tc.want || got.RolledBackTo != tc.to {
			t.Errorf("%s to %q: rolled_back = %v at %v to %q", tc.result, tc.to, got.RolledBack, got.RolledBackAt, got.RolledBackTo)
		}
	}
}

func TestJoinKeepsTheFirstWatchResult(t *testing.T) {
	at := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	dep := Record{ID: "d1", Time: at, Project: "p", Env: "e", Service: "s", OK: true,
		Watch: &Watch{State: WatchWatching, Until: at.Add(time.Hour)}}
	watch := func(min int, result string) Record {
		return Record{Kind: KindWatch, DeployID: "d1", Time: at.Add(time.Duration(min) * time.Minute),
			Project: "p", Env: "e", Service: "s", Result: result}
	}
	for name, recs := range map[string][]Record{
		"later":        {dep, watch(1, ResultRollbackFailed), watch(2, ResultPassed)},
		"duplicate":    {dep, watch(1, ResultRollbackFailed), watch(1, ResultPassed)},
		"out of order": {dep, watch(2, ResultPassed), watch(1, ResultRollbackFailed)},
	} {
		got := Join(recs, at.Add(2*time.Hour))
		if len(got) != 1 || got[0].Watch.Result != ResultRollbackFailed {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
