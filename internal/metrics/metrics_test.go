package metrics

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/madelinecameron/houseparty/internal/history"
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
	if err := Push(context.Background(), nil, srv.URL+"/", rec); err != nil {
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
	if err := Push(context.Background(), nil, srv.URL, rec); err == nil || !strings.Contains(err.Error(), "bad line") {
		t.Errorf("err = %v", err)
	}
}

func TestURLDefaultsToTheFixtureStore(t *testing.T) {
	t.Setenv(URLEnv, "")
	if got := URL(); got != DefaultURL {
		t.Errorf("URL() = %q, want %q", got, DefaultURL)
	}
	t.Setenv(URLEnv, "https://metrics.example.invalid:8428")
	if got := URL(); got != "https://metrics.example.invalid:8428" {
		t.Errorf("URL() = %q", got)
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
	if err := Push(context.Background(), nil, srv.URL, rec); err == nil {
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
