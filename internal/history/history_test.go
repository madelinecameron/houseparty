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
		{Filter{Project: "acme"}, false},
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
