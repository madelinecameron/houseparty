package leadtime

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestGitHubRepo(t *testing.T) {
	for in, want := range map[string]string{
		"https://github.com/Example-Org/toolkit": "Example-Org/toolkit",
		"https://github.com/o/r.git":             "o/r",
		"https://github.com/o/r/":                "o/r",
		"git@github.com:example-org/acme.git":    "example-org/acme",
		"ssh://git@github.com/o/r.git":           "o/r",
		"https://gitlab.com/o/r":                 "",
		"https://github.com/o":                   "",
		"https://github.com/o/r/tree/main":       "",
		"/Users/me/code/repo":                    "",
		"":                                       "",
	} {
		got, ok := GitHubRepo(in)
		if got != want || ok != (want != "") {
			t.Errorf("GitHubRepo(%q) = %q, %v; want %q", in, got, ok, want)
		}
	}
}

// fakeGitHub answers the paths Measure asks for from a fixed table and
// remembers what was asked.
type fakeGitHub struct {
	answers map[string]string
	asked   []string
}

func (f *fakeGitHub) get(_ context.Context, path string) ([]byte, error) {
	f.asked = append(f.asked, path)
	body, ok := f.answers[path]
	if !ok {
		return nil, fmt.Errorf("unexpected path %s", path)
	}
	return []byte(body), nil
}

var deployedAt = time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)

func TestMeasureFindsPullRequestsShippedForTheFirstTime(t *testing.T) {
	gh := &fakeGitHub{answers: map[string]string{
		"repos/o/r/compare/ccc3333...main?per_page=1": `{"ahead_by": 2}`,
		"repos/o/r/compare/aaa1111...ccc3333?per_page=100&page=1": `{"total_commits": 2, "commits": [
			{"sha": "BBB2222000", "commit": {"committer": {"date": "2026-11-01T09:00:00Z"}}},
			{"sha": "ccc3333000", "commit": {"committer": {"date": "2026-11-01T11:00:00Z"}}}]}`,
		"repos/o/r/pulls?state=closed&base=main&sort=updated&direction=desc&per_page=100&page=1": `[
			{"number": 3, "merged_at": "2026-11-01T11:00:00Z", "merge_commit_sha": "ccc3333000", "updated_at": "2026-11-01T11:00:00Z"},
			{"number": 4, "merged_at": null, "merge_commit_sha": "ccc3333000", "updated_at": "2026-11-01T10:30:00Z"},
			{"number": 2, "merged_at": "2026-11-01T09:00:00Z", "merge_commit_sha": "bbb2222000", "updated_at": "2026-11-01T09:00:00Z"},
			{"number": 1, "merged_at": "2026-10-30T09:00:00Z", "merge_commit_sha": "aaa1111000", "updated_at": "2026-10-30T09:00:00Z"}]`,
	}}
	got, err := Measure(context.Background(), gh.get, "o/r", "main", "aaa1111", "ccc3333", deployedAt)
	if err != nil {
		t.Fatal(err)
	}
	want := &Report{Ahead: 2, MergeToDeploy: []time.Duration{time.Hour, 3 * time.Hour}, PRs: []int{3, 2},
		Commits: []string{"bbb2222000", "ccc3333000"}}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("report = %+v, want %+v", got, want)
	}
}

func TestMeasureWithoutAPreviousRevisionOnlyCountsAhead(t *testing.T) {
	gh := &fakeGitHub{answers: map[string]string{
		"repos/o/r/compare/ccc3333...main?per_page=1": `{"ahead_by": 0}`,
	}}
	for _, previous := range []string{"", "ccc3333000"} {
		got, err := Measure(context.Background(), gh.get, "o/r", "main", previous, "ccc3333", deployedAt)
		if err != nil || got.Ahead != 0 || got.MergeToDeploy != nil {
			t.Errorf("previous %q: report = %+v, err = %v", previous, got, err)
		}
	}
}

func TestMeasureStopsPagingPastTheOldestShippedCommit(t *testing.T) {
	var page []string
	for i := 0; i < 100; i++ {
		page = append(page, `{"number": 1, "merged_at": "2026-10-01T00:00:00Z", "merge_commit_sha": "x", "updated_at": "2026-10-01T00:00:00Z"}`)
	}
	gh := &fakeGitHub{answers: map[string]string{
		"repos/o/r/compare/bbb2222...main?per_page=1": `{"ahead_by": 0}`,
		"repos/o/r/compare/aaa1111...bbb2222?per_page=100&page=1": `{"total_commits": 1, "commits": [
			{"sha": "bbb2222", "commit": {"committer": {"date": "2026-11-01T09:00:00Z"}}}]}`,
		"repos/o/r/pulls?state=closed&base=main&sort=updated&direction=desc&per_page=100&page=1": "[" + strings.Join(page, ",") + "]",
	}}
	got, err := Measure(context.Background(), gh.get, "o/r", "main", "aaa1111", "bbb2222", deployedAt)
	if err != nil || len(got.MergeToDeploy) != 0 {
		t.Fatalf("report = %+v, err = %v (asked %v)", got, err, gh.asked)
	}
}

func TestMeasureReportsGitHubFailures(t *testing.T) {
	down := func(context.Context, string) ([]byte, error) { return nil, errors.New("no network") }
	if _, err := Measure(context.Background(), down, "o/r", "main", "a", "b", deployedAt); err == nil || !strings.Contains(err.Error(), "no network") {
		t.Errorf("err = %v", err)
	}
}

func TestChangedFilesListsOldAndNewNames(t *testing.T) {
	gh := &fakeGitHub{answers: map[string]string{
		"repos/o/r/compare/aaa...bbb?per_page=1": `{"files": [{"filename": "db/2.sql"}, {"filename": "app/new.go", "previous_filename": "db/old.go"}]}`,
	}}
	files, err := ChangedFiles(context.Background(), gh.get, "o/r", "aaa", "bbb")
	if err != nil || !reflect.DeepEqual(files, []string{"db/2.sql", "app/new.go", "db/old.go"}) {
		t.Fatalf("files = %v, %v", files, err)
	}
	many := `{"files": [` + strings.TrimSuffix(strings.Repeat(`{"filename": "f"},`, maxCompareFiles), ",") + `]}`
	gh.answers["repos/o/r/compare/aaa...ccc?per_page=1"] = many
	if _, err := ChangedFiles(context.Background(), gh.get, "o/r", "aaa", "ccc"); err == nil {
		t.Fatal("a compare that may be cut short was trusted")
	}
}
