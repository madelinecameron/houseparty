package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/leadtime"
	"github.com/madelinecameron/houseparty/internal/secrets"
)

// TestMain points the config dir at a temp dir so no test, deploy tests
// included, writes to the real ~/.houseparty.
func TestMain(m *testing.M) {
	if args, ok := os.LookupEnv(asCLIEnv); ok {
		runAsCLI(args)
	}
	dir, err := os.MkdirTemp("", "houseparty-home")
	if err != nil {
		panic(err)
	}
	os.Setenv("HOUSEPARTY_HOME", dir)
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

func isolatedHome(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("HOUSEPARTY_HOME", dir)
	return dir
}

func TestDeployRecordsSuccessInHistory(t *testing.T) {
	home := isolatedHome(t)
	fakeSSH(t)
	t.Setenv("HP_TEST_STRIPE", "s")
	t.Setenv("HP_TEST_DB", "d")
	poppyConfig := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(poppyConfig, []byte(`{"machine":"laptop"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POPPY_CONFIG", poppyConfig)
	ctx, out := deployCtx(t, secrets.Default())
	if err := runDeploy(ctx, []string{"proj", "prod", "web"}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got, _, err := history.Read(history.Path(home))
	if err != nil || len(got) != 1 {
		t.Fatalf("want one record, got %+v (%v)", got, err)
	}
	r := got[0]
	if r.Project != "proj" || r.Env != "prod" || r.Service != "web" || r.Method != "compose" || r.Host != "box" || !r.OK || r.Machine != "laptop" {
		t.Errorf("record = %+v", r)
	}
}

func TestDeployRecordsFailureInHistory(t *testing.T) {
	home := isolatedHome(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte("#!/bin/sh\ncat >/dev/null\nexit 3\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("HP_TEST_STRIPE", "s")
	t.Setenv("HP_TEST_DB", "d")
	ctx, _ := deployCtx(t, secrets.Default())
	if err := runDeploy(ctx, []string{"proj", "prod", "web"}); err == nil {
		t.Fatal("expected the deploy to fail")
	}
	got, _, _ := history.Read(history.Path(home))
	if len(got) != 1 || got[0].OK || !strings.Contains(got[0].Error, "exit status 3") {
		t.Fatalf("want one failed record, got %+v", got)
	}
}

func TestDeployDoesNotRecordDryRunsOrAbortedDeploys(t *testing.T) {
	home := isolatedHome(t)
	ctx, _ := deployCtx(t, refusingResolver{t})
	ctx.DryRun = true
	if err := runDeploy(ctx, []string{"proj", "prod", "web"}); err != nil {
		t.Fatal(err)
	}

	fakeSSH(t)
	os.Unsetenv("HP_TEST_STRIPE")
	t.Setenv("HP_TEST_DB", "d")
	ctx, _ = deployCtx(t, secrets.Default())
	if err := runDeploy(ctx, []string{"proj", "prod", "web"}); err == nil {
		t.Fatal("expected an unresolved secret to abort the deploy")
	}

	if _, err := os.Stat(history.Path(home)); !os.IsNotExist(err) {
		t.Errorf("history was written for a deploy that touched nothing: %v", err)
	}
}

func historyCtx(t *testing.T, records ...history.Record) (*Context, *bytes.Buffer) {
	t.Helper()
	home := isolatedHome(t)
	for _, r := range records {
		if err := history.Append(history.Path(home), r); err != nil {
			t.Fatal(err)
		}
	}
	var out bytes.Buffer
	return &Context{
		Cfg: &config.Config{}, Out: &out, Err: &out,
		Now: func() time.Time { return time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC) },
	}, &out
}

func TestHistoryListsNewestFirstAndFilters(t *testing.T) {
	base := time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)
	ctx, out := historyCtx(t,
		history.Record{Time: base.AddDate(0, 0, -10), Project: "acme", Env: "prod", Service: "web", OK: true},
		history.Record{Time: base.Add(time.Hour), Project: "globex", Env: "prod", Service: "api", Error: "boom"},
		history.Record{Time: base.Add(2 * time.Hour), Project: "acme", Env: "prod", Service: "worker", OK: true},
	)
	ctx.JSON = true

	run := func(args ...string) []history.Record {
		t.Helper()
		out.Reset()
		if err := runHistory(ctx, args); err != nil {
			t.Fatal(err)
		}
		var got []history.Record
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
		return got
	}
	services := func(rs []history.Record) string {
		var s []string
		for _, r := range rs {
			s = append(s, r.Service)
		}
		return strings.Join(s, ",")
	}

	if got := services(run()); got != "worker,api,web" {
		t.Errorf("all = %s", got)
	}
	if got := services(run("acme")); got != "worker,web" {
		t.Errorf("acme = %s", got)
	}
	if got := services(run("--since", "7d")); got != "worker,api" {
		t.Errorf("since 7d = %s", got)
	}
	if got := services(run("--failed")); got != "api" {
		t.Errorf("failed = %s", got)
	}
	if got := services(run("-n", "1")); got != "worker" {
		t.Errorf("-n 1 = %s", got)
	}
	if got := run("nope"); len(got) != 0 {
		t.Errorf("unknown project = %+v", got)
	}
	for _, args := range [][]string{
		{"acme", "prod", "worker"},
		{"acme/prod/worker"},
		{"acme prod worker"},
		{"acme prod", "--since", "7d", "worker"},
		{"--since", "7d", "acme", "prod", "worker"},
	} {
		if got := services(run(args...)); got != "worker" {
			t.Errorf("%q = %s", args, got)
		}
	}
}

func TestHistorySaysWhichFilterMatchedNothing(t *testing.T) {
	ctx, out := historyCtx(t, history.Record{Time: time.Now(), Project: "acme", Env: "prod", Service: "web", OK: true})
	if err := runHistory(ctx, []string{"acme", "dev"}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "no deploys of acme/dev recorded") {
		t.Errorf("out = %s", out)
	}
}

func TestHistoryTable(t *testing.T) {
	ctx, out := historyCtx(t, history.Record{
		Time: time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC), Project: "acme", Env: "prod",
		Service: "web", Method: "compose", Duration: 42 * time.Second, User: "operator", Machine: "laptop",
	})
	if err := runHistory(ctx, nil); err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"acme", "web", "compose", "failed", "42s", "operator@laptop"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("table missing %q:\n%s", want, out)
		}
	}
}

func TestParseSince(t *testing.T) {
	at := time.Date(2026, 10, 31, 12, 0, 0, 0, time.UTC)
	for in, want := range map[string]time.Time{
		"7d":  at.AddDate(0, 0, -7),
		"36h": at.Add(-36 * time.Hour),
	} {
		got, err := parseSince(in, at)
		if err != nil || !got.Equal(want) {
			t.Errorf("parseSince(%q) = %v, %v; want %v", in, got, err, want)
		}
	}
	if got, err := parseSince("2026-10-01", at); err != nil || got.Day() != 1 || got.Month() != time.October {
		t.Errorf("date = %v, %v", got, err)
	}
	if _, err := parseSince("last week", at); err == nil {
		t.Error("want an error for an unparseable --since")
	}
}

const sourcedManifest = `project: proj
env: prod
services:
  - name: web
    role: app
    connect: ssh
    host: box
    source:
      repo: https://github.com/example/proj
      revision_from: file
      revision_path: /srv/proj/REVISION
    deploy:
      method: compose
      path: /srv/proj
      service: app
`

func TestDeployRecordsRevisionAndHandsItToPoppy(t *testing.T) {
	home := isolatedHome(t)
	dir := t.TempDir()
	script := "#!/bin/sh\ncase \"$*\" in *REVISION*) echo 0123456789abcdef0123456789abcdef01234567;; *) cat >/dev/null;; esac\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "prod.yaml"), []byte(sourcedManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	var published []history.Record
	ctx := &Context{Cfg: &config.Config{RegistryPath: root}, Out: &out, Err: &out, Resolver: secrets.Default(),
		PublishDeploy: func(r history.Record) error { published = append(published, r); return nil }}
	if err := runDeploy(ctx, []string{"proj", "prod", "web"}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}

	got, _, err := history.Read(history.Path(home))
	if err != nil || len(got) != 1 {
		t.Fatalf("want one record, got %+v (%v)", got, err)
	}
	r := got[0]
	if r.Revision != "0123456789abcdef0123456789abcdef01234567" || r.Repo != "https://github.com/example/proj" || r.Branch != "main" || r.ID == "" {
		t.Errorf("record = %+v\n%s", r, out.String())
	}
	if len(published) != 1 || published[0].ID != r.ID || published[0].Revision != r.Revision {
		t.Errorf("published = %+v, want the logged record", published)
	}
}

func TestDeployStillRecordsWhenPoppyAndMetricsRefuse(t *testing.T) {
	home := isolatedHome(t)
	fakeSSH(t)
	t.Setenv("HP_TEST_STRIPE", "s")
	t.Setenv("HP_TEST_DB", "d")
	ctx, out := deployCtx(t, secrets.Default())
	ctx.PublishDeploy = func(history.Record) error { return errors.New("hub unreachable") }
	pushed := 0
	ctx.PushMetrics = func(history.Record, *leadtime.Report) error { pushed++; return errors.New("store down") }
	if err := runDeploy(ctx, []string{"proj", "prod", "web"}); err != nil {
		t.Fatalf("a poppy failure failed the deploy: %v", err)
	}
	if got, _, _ := history.Read(history.Path(home)); len(got) != 1 {
		t.Errorf("records = %d, want 1", len(got))
	}
	if !strings.Contains(out.String(), "hub unreachable") || !strings.Contains(out.String(), "store down") {
		t.Errorf("the poppy and metrics failures were not reported: %s", out)
	}
	if pushed != 1 {
		t.Errorf("metrics pushed %d times, want 1", pushed)
	}
}

func TestHistoryReadsTheFleetAndKeepsUnpublishedLocalDeploys(t *testing.T) {
	base := time.Date(2026, 10, 31, 0, 0, 0, 0, time.UTC)
	published := history.Record{ID: "a1", Time: base, Project: "acme", Env: "prod", Service: "web", OK: true, Machine: "laptop"}
	ctx, out := historyCtx(t,
		published,
		history.Record{ID: "b2", Time: base.Add(2 * time.Hour), Project: "acme", Env: "prod", Service: "worker", OK: true, Machine: "laptop"},
	)
	var asked time.Duration
	ctx.FleetDeploys = func(since time.Duration) ([]history.Record, error) {
		asked = since
		return []history.Record{
			{ID: "c3", Time: base.Add(time.Hour), Project: "example-ops", Env: "prod", Service: "notifications", OK: true, Machine: "example-workstation"},
			published,
		}, nil
	}
	ctx.JSON = true
	if err := runHistory(ctx, []string{"--since", "7d"}); err != nil {
		t.Fatal(err)
	}
	var got []history.Record
	if err := json.Unmarshal(out.Bytes(), &got); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	var ids []string
	for _, r := range got {
		ids = append(ids, r.ID)
	}
	if strings.Join(ids, ",") != "b2,c3,a1" {
		t.Errorf("ids = %v, want b2,c3,a1", ids)
	}
	if asked != 7*24*time.Hour {
		t.Errorf("asked poppy for %s, want 168h", asked)
	}
}

func TestHistoryFallsBackToTheLocalLog(t *testing.T) {
	ctx, out := historyCtx(t, history.Record{ID: "a1", Time: time.Date(2026, 10, 31, 9, 0, 0, 0, time.UTC),
		Project: "acme", Env: "prod", Service: "web", OK: true})
	ctx.FleetDeploys = func(time.Duration) ([]history.Record, error) {
		return nil, errors.New("poppy deploys: exit status 2: unknown command")
	}
	if err := runHistory(ctx, nil); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "unknown command; showing this machine's log only") || !strings.Contains(out.String(), "web") {
		t.Errorf("out:\n%s", out)
	}
}

func TestHistoryLocalSkipsPoppy(t *testing.T) {
	ctx, _ := historyCtx(t)
	ctx.FleetDeploys = func(time.Duration) ([]history.Record, error) {
		t.Error("--local asked poppy")
		return nil, nil
	}
	if err := runHistory(ctx, []string{"--local"}); err != nil {
		t.Fatal(err)
	}
}

func TestDeployRecordsAComposeImageRevision(t *testing.T) {
	home := isolatedHome(t)
	dir := t.TempDir()
	script := "#!/bin/sh\ncase \"$*\" in *'compose ps -q'*) echo ' ghcr.io/example/proj:sha-abc1234';; *) cat >/dev/null;; esac\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))

	manifest := strings.Replace(sourcedManifest, "      revision_from: file\n      revision_path: /srv/proj/REVISION\n", "", 1)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "prod.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	ctx := &Context{Cfg: &config.Config{RegistryPath: root}, Out: &out, Err: &out, Resolver: secrets.Default()}
	if err := runDeploy(ctx, []string{"proj", "prod", "web"}); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	got, _, _ := history.Read(history.Path(home))
	if len(got) != 1 || got[0].Revision != "abc1234" {
		t.Fatalf("records = %+v\n%s", got, out.String())
	}
}

func TestDeployMeasuresLeadTimeFromThePreviousRevision(t *testing.T) {
	isolatedHome(t)
	dir := t.TempDir()
	revFile := filepath.Join(dir, "rev")
	script := "#!/bin/sh\ncase \"$*\" in *'compose ps -q'*) echo \"$(cat " + revFile + ") ghcr.io/example/proj:latest\";; *) cat >/dev/null;; esac\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	manifest := strings.Replace(sourcedManifest, "      revision_from: file\n      revision_path: /srv/proj/REVISION\n", "", 1)
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "prod.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}

	var out bytes.Buffer
	var previous []string
	var reports []*leadtime.Report
	clock := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
	ctx := &Context{
		Cfg: &config.Config{RegistryPath: root}, Out: &out, Err: &out, Resolver: secrets.Default(),
		Now: func() time.Time { clock = clock.Add(time.Second); return clock },
		LeadTime: func(r history.Record, prev string) (*leadtime.Report, error) {
			previous = append(previous, prev)
			if prev == "" {
				return nil, errors.New("github unreachable")
			}
			return &leadtime.Report{Ahead: 1}, nil
		},
		PushMetrics: func(_ history.Record, lt *leadtime.Report) error { reports = append(reports, lt); return nil },
	}
	for _, rev := range []string{"aaaaaaa1111", "bbbbbbb2222"} {
		if err := os.WriteFile(revFile, []byte(rev), 0o600); err != nil {
			t.Fatal(err)
		}
		if err := runDeploy(ctx, []string{"proj", "prod", "web"}); err != nil {
			t.Fatalf("a lead time failure failed the deploy: %v\n%s", err, out.String())
		}
	}
	if !reflect.DeepEqual(previous, []string{"", "aaaaaaa1111"}) {
		t.Errorf("previous revisions = %q", previous)
	}
	if len(reports) != 2 || reports[0] != nil || reports[1] == nil || reports[1].Ahead != 1 {
		t.Errorf("pushed reports = %+v", reports)
	}
	if !strings.Contains(out.String(), "github unreachable") {
		t.Errorf("the lead time failure was not reported: %s", out.String())
	}
}

func TestDeploySkipsLeadTimeWithoutARevision(t *testing.T) {
	isolatedHome(t)
	fakeSSH(t)
	t.Setenv("HP_TEST_STRIPE", "s")
	t.Setenv("HP_TEST_DB", "d")
	ctx, out := deployCtx(t, secrets.Default())
	ctx.LeadTime = func(history.Record, string) (*leadtime.Report, error) {
		t.Error("measured a deploy with no revision")
		return nil, nil
	}
	if err := runDeploy(ctx, []string{"proj", "prod", "web"}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
}

func TestDeployWithoutAHealthCheckRecordsFalse(t *testing.T) {
	isolatedHome(t)
	fakeSSH(t)
	t.Setenv("HP_TEST_STRIPE", "s")
	t.Setenv("HP_TEST_DB", "d")
	ctx, out := deployCtx(t, secrets.Default())
	if err := runDeploy(ctx, []string{"proj", "prod", "web"}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	got := historyJSON(t, ctx, out)
	if len(got) != 1 {
		t.Fatalf("records = %v", got)
	}
	if v, ok := got[0]["health_check"]; !ok || v != false {
		t.Errorf("health_check = %v (present %v); want false, not missing", v, ok)
	}
	if _, ok := got[0]["rolled_back"]; ok {
		t.Errorf("a deploy that was not rolled back has rolled_back = %v", got[0]["rolled_back"])
	}
}

func TestPreviousRevisionSkipsDeploysTheirWatchReverted(t *testing.T) {
	isolatedHome(t)
	at := time.Date(2026, 12, 23, 10, 0, 0, 0, time.UTC)
	svc := history.Record{Project: "p", Env: "e", Service: "s", OK: true}
	good, reverted := svc, svc
	good.ID, good.Time, good.Revision = "a", at, "aaa"
	// A fleet record published before rolled_back was joined in: only its
	// watch says it was reverted.
	reverted.ID, reverted.Time, reverted.Revision = "b", at.Add(time.Hour), "bbb"
	reverted.Watch = &history.Watch{State: history.WatchDone, Result: history.ResultRolledBack, RolledBackTo: "aaa"}
	ctx := &Context{FleetDeploys: func(time.Duration) ([]history.Record, error) {
		return []history.Record{good, reverted}, nil
	}}
	next := svc
	next.ID, next.Time = "c", at.Add(2*time.Hour)
	if got := ctx.previousRevision(next); got != "aaa" {
		t.Errorf("previous revision = %q, want aaa, what ran after the revert", got)
	}
}

func TestHistoryKeepsTheFirstWatchResultLocalAndFleet(t *testing.T) {
	base := time.Date(2026, 12, 21, 9, 0, 0, 0, time.UTC)
	dep := history.Record{ID: "d2", Time: base, Project: "acme", Env: "prod", Service: "web", OK: true,
		Watch: &history.Watch{State: history.WatchWatching, Until: base.Add(10 * time.Minute)}}
	watch := func(at time.Time, result string) history.Record {
		return history.Record{ID: "w" + result, Kind: history.KindWatch, DeployID: "d2", Time: at,
			Project: "acme", Env: "prod", Service: "web", Result: result}
	}
	failed := watch(base.Add(10*time.Minute), history.ResultRollbackFailed)
	later := watch(base.Add(2*time.Hour), history.ResultPassed)
	// Poppy returns deploys already joined: its copy holds the late result.
	stale := history.Join([]history.Record{dep, later}, base.Add(3*time.Hour))
	for name, tc := range map[string]struct {
		local, fleet []history.Record
	}{
		"local log, later result": {local: []history.Record{dep, failed, later}},
		"fleet, later result":     {fleet: history.Join([]history.Record{dep, later, failed}, base.Add(3*time.Hour))},
		"local first, fleet late": {local: []history.Record{dep, failed}, fleet: stale},
		"fleet first, local late": {local: []history.Record{dep, later}, fleet: history.Join([]history.Record{dep, failed}, base.Add(3*time.Hour))},
	} {
		ctx, out := historyCtx(t, tc.local...)
		if tc.fleet != nil {
			ctx.FleetDeploys = func(time.Duration) ([]history.Record, error) { return tc.fleet, nil }
		}
		ctx.JSON = true
		if err := runHistory(ctx, nil); err != nil {
			t.Fatal(err)
		}
		var got []history.Record
		if err := json.Unmarshal(out.Bytes(), &got); err != nil {
			t.Fatal(err)
		}
		if len(got) != 1 || got[0].Watch.Result != history.ResultRollbackFailed {
			t.Errorf("%s: %+v", name, got)
		}
	}
}
