package metrics

import (
	"context"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/leadtime"
)

var rec = history.Record{
	Time: time.UnixMilli(1793534400000), Project: "example-ops", Env: "prod", Service: "notifications",
	OK: true, Duration: 1500 * time.Millisecond, Revision: "abc",
}

func TestLines(t *testing.T) {
	want := `houseparty_deploy_timestamp_seconds{project="example-ops",env="prod",service="notifications",outcome="ok"} 1793534400 1793534400000
houseparty_deploy_duration_seconds{project="example-ops",env="prod",service="notifications",outcome="ok"} 1.5 1793534400000
`
	if got := Lines(rec); got != want {
		t.Errorf("lines:\n%s\nwant:\n%s", got, want)
	}
	failed := rec
	failed.OK, failed.Service = false, `we"ird`
	if got := Lines(failed); !strings.Contains(got, `service="we\"ird",outcome="failed"`) {
		t.Errorf("failed lines = %s", got)
	}
	if strings.Contains(Lines(rec), "abc") {
		t.Error("a revision reached a label")
	}
}

func TestPush(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/v1/import/prometheus" || r.Method != http.MethodPost {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		b, _ := io.ReadAll(r.Body)
		got = string(b)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	if err := Push(context.Background(), nil, srv.URL+"/", rec, nil); err != nil {
		t.Fatal(err)
	}
	if got != Lines(rec) {
		t.Errorf("body = %q", got)
	}
}

func TestPushReportsAFailure(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Error(w, "bad line", http.StatusBadRequest)
	}))
	defer srv.Close()
	if err := Push(context.Background(), nil, srv.URL, rec, nil); err == nil || !strings.Contains(err.Error(), "bad line") {
		t.Errorf("err = %v", err)
	}
}

func TestURLPrefersTheEnvironmentOverTheLookup(t *testing.T) {
	lookup := func() (string, error) { return "http://registry.example:8428", nil }
	t.Setenv(URLEnv, "")
	if got, err := URL(lookup); err != nil || got != "http://registry.example:8428" {
		t.Errorf("URL() = %q, %v", got, err)
	}
	t.Setenv(URLEnv, "http://vm.example:8428")
	if got, err := URL(lookup); err != nil || got != "http://vm.example:8428" {
		t.Errorf("URL() = %q, %v", got, err)
	}
}

func TestURLSaysWhatToSetWhenNothingIsFound(t *testing.T) {
	t.Setenv(URLEnv, "")
	_, err := URL(func() (string, error) { return "", errors.New("no service named metrics") })
	if err == nil || !strings.Contains(err.Error(), URLEnv+" is unset") || !strings.Contains(err.Error(), "no service named metrics") {
		t.Errorf("err = %v", err)
	}
}

func TestPushGivesUpOnAStoreThatDoesNotAnswer(t *testing.T) {
	release := make(chan struct{})
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		<-release
	}))
	defer srv.Close()
	defer close(release)
	start := time.Now()
	if err := Push(context.Background(), nil, srv.URL, rec, nil); err == nil {
		t.Fatal("a store that never answered was reported as a success")
	}
	if took := time.Since(start); took > Timeout+time.Second {
		t.Errorf("push took %s, want about %s", took, Timeout)
	}
}

func TestLinesMarksARolledBackDeploy(t *testing.T) {
	r := history.Record{Project: "p", Env: "prod", Service: "web", RolledBack: true, RolledBackTo: "abc"}
	if got := Lines(r); !strings.Contains(got, `outcome="rolled_back"`) {
		t.Errorf("lines = %s", got)
	}
	r.RolledBack = false
	if got := Lines(r); !strings.Contains(got, `outcome="failed"`) {
		t.Errorf("a rollback that did not work is a plain failure: %s", got)
	}
}

func TestLeadTimeLines(t *testing.T) {
	if got := LeadTimeLines(rec, nil); got != "" {
		t.Errorf("nil report = %q", got)
	}
	ahead := LeadTimeLines(rec, &leadtime.Report{Ahead: 3})
	if want := "houseparty_deploy_main_ahead_commits{project=\"example-ops\",env=\"prod\",service=\"notifications\"} 3 1793534400000\n"; ahead != want {
		t.Errorf("ahead only:\n%s\nwant:\n%s", ahead, want)
	}

	got := LeadTimeLines(rec, &leadtime.Report{MergeToDeploy: []time.Duration{10 * time.Minute, 2 * 24 * time.Hour}})
	want := `houseparty_deploy_main_ahead_commits{project="example-ops",env="prod",service="notifications"} 0 1793534400000
houseparty_pr_merge_to_deploy_seconds_bucket{project="example-ops",env="prod",le="300"} 0 1793534400000
houseparty_pr_merge_to_deploy_seconds_bucket{project="example-ops",env="prod",le="3600"} 1 1793534400000
houseparty_pr_merge_to_deploy_seconds_bucket{project="example-ops",env="prod",le="21600"} 1 1793534400000
houseparty_pr_merge_to_deploy_seconds_bucket{project="example-ops",env="prod",le="86400"} 1 1793534400000
houseparty_pr_merge_to_deploy_seconds_bucket{project="example-ops",env="prod",le="259200"} 2 1793534400000
houseparty_pr_merge_to_deploy_seconds_bucket{project="example-ops",env="prod",le="604800"} 2 1793534400000
houseparty_pr_merge_to_deploy_seconds_bucket{project="example-ops",env="prod",le="+Inf"} 2 1793534400000
houseparty_pr_merge_to_deploy_seconds_sum{project="example-ops",env="prod"} 173400 1793534400000
houseparty_pr_merge_to_deploy_seconds_count{project="example-ops",env="prod"} 2 1793534400000
`
	if got != want {
		t.Errorf("lines:\n%s\nwant:\n%s", got, want)
	}
}

func TestPushSendsLeadTime(t *testing.T) {
	var got string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		got = string(b)
	}))
	defer srv.Close()
	if err := Push(context.Background(), nil, srv.URL, rec, &leadtime.Report{Ahead: 1}); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, "houseparty_deploy_timestamp_seconds") || !strings.Contains(got, "houseparty_deploy_main_ahead_commits") {
		t.Errorf("body = %s", got)
	}
}

func TestWatchLines(t *testing.T) {
	w := history.Record{Kind: history.KindWatch, Time: time.UnixMilli(1793535300000), Project: "example-ops", Env: "prod", Service: "notifications", Result: history.ResultRolledBack}
	want := `houseparty_deploy_watch_total{project="example-ops",env="prod",service="notifications",result="rolled_back"} 1 1793535300000` + "\n"
	if got := WatchLines(w); got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
	if strings.Contains(Lines(rec), "watch") {
		t.Errorf("the deploy series must not change: %s", Lines(rec))
	}
}

func TestDrainLines(t *testing.T) {
	d := Drain{Project: "example-queue", Env: "dev", Service: "queue-worker", Result: "ready",
		Waited: 95 * time.Second, Time: time.UnixMilli(1700000000123)}
	want := `houseparty_drain_total{project="example-queue",env="dev",service="queue-worker",result="ready"} 1 1700000000123
houseparty_drain_wait_seconds{project="example-queue",env="dev",service="queue-worker",result="ready"} 95 1700000000123
`
	if got := DrainLines(d); got != want {
		t.Errorf("got\n%s\nwant\n%s", got, want)
	}
}
