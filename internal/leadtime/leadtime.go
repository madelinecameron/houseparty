// Package leadtime measures how far a deploy is from its source branch on
// GitHub: how many commits on the branch it does not ship yet, and how long
// each pull request it ships for the first time waited between merge and
// deploy.
package leadtime

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/url"
	"os/exec"
	"strings"
	"time"
)

// Getter fetches a GitHub REST API path, such as "repos/o/r/pulls?state=closed",
// and returns the JSON body.
type Getter func(ctx context.Context, path string) ([]byte, error)

// Timeout bounds one Measure, so GitHub never holds up a deploy for long.
const Timeout = 15 * time.Second

// GH is a Getter that runs `gh api`, which brings its own authentication.
func GH(ctx context.Context, path string) ([]byte, error) {
	cmd := exec.CommandContext(ctx, "gh", "api", path)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		if msg, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n"); msg != "" {
			return nil, fmt.Errorf("gh api %s: %w: %s", path, err, msg)
		}
		return nil, fmt.Errorf("gh api %s: %w", path, err)
	}
	return out, nil
}

// Report is what one deploy measured.
type Report struct {
	// Ahead is how many commits on the source branch the deploy does not ship.
	Ahead int
	// MergeToDeploy holds one wait per pull request whose merge commit this
	// deploy ships and the previous one did not.
	MergeToDeploy []time.Duration
	// PRs are the numbers of those pull requests, in the same order.
	PRs []int
	// Commits are the SHAs the deploy ships and the previous one did not,
	// oldest first as GitHub's compare lists them. Empty when previous is
	// unknown or the same commit.
	Commits []string
}

// GitHubRepo returns "owner/name" for a GitHub remote URL in https, ssh or
// scp form, and false for anything else.
func GitHubRepo(remote string) (string, bool) {
	s := strings.TrimSpace(remote)
	switch {
	case strings.HasPrefix(s, "git@github.com:"):
		s = strings.TrimPrefix(s, "git@github.com:")
	default:
		u, err := url.Parse(s)
		if err != nil || !strings.EqualFold(u.Hostname(), "github.com") {
			return "", false
		}
		s = u.Path
	}
	s = strings.TrimSuffix(strings.Trim(s, "/"), ".git")
	owner, name, ok := strings.Cut(s, "/")
	if !ok || owner == "" || name == "" || strings.Contains(name, "/") {
		return "", false
	}
	return owner + "/" + name, true
}

// Measure compares deployed with the tip of branch in repo ("owner/name"),
// and, when previous is known, finds the pull requests merged into branch
// whose merge commits are in previous..deployed. deployedAt is when the deploy
// finished.
func Measure(ctx context.Context, get Getter, repo, branch, previous, deployed string, deployedAt time.Time) (*Report, error) {
	ctx, cancel := context.WithTimeout(ctx, Timeout)
	defer cancel()

	var ahead compare
	if err := getJSON(ctx, get, comparePath(repo, deployed, branch)+"?per_page=1", &ahead); err != nil {
		return nil, err
	}
	report := &Report{Ahead: ahead.AheadBy}
	if previous == "" || sameCommit(previous, deployed) {
		return report, nil
	}

	commits, oldest, err := commitsBetween(ctx, get, repo, previous, deployed)
	if err != nil || len(commits) == 0 {
		return report, err
	}
	report.Commits = commits
	shipped := map[string]bool{}
	for _, sha := range commits {
		shipped[sha] = true
	}
	report.MergeToDeploy, report.PRs, err = mergedInto(ctx, get, repo, branch, shipped, oldest, deployedAt)
	return report, err
}

type compare struct {
	AheadBy      int `json:"ahead_by"`
	TotalCommits int `json:"total_commits"`
	Commits      []struct {
		SHA    string `json:"sha"`
		Commit struct {
			Committer struct {
				Date time.Time `json:"date"`
			} `json:"committer"`
		} `json:"commit"`
	} `json:"commits"`
}

type pull struct {
	Number         int        `json:"number"`
	MergedAt       *time.Time `json:"merged_at"`
	MergeCommitSHA string     `json:"merge_commit_sha"`
	UpdatedAt      time.Time  `json:"updated_at"`
}

const (
	perPage      = 100
	maxPages     = 10
	maxPullPages = 5
)

// commitsBetween lists the commits deployed has and previous does not, oldest
// first, and the oldest committer date among them.
func commitsBetween(ctx context.Context, get Getter, repo, previous, deployed string) ([]string, time.Time, error) {
	var commits []string
	var oldest time.Time
	for page := 1; page <= maxPages; page++ {
		var c compare
		path := fmt.Sprintf("%s?per_page=%d&page=%d", comparePath(repo, previous, deployed), perPage, page)
		if err := getJSON(ctx, get, path, &c); err != nil {
			return nil, time.Time{}, err
		}
		for _, cm := range c.Commits {
			commits = append(commits, strings.ToLower(cm.SHA))
			if d := cm.Commit.Committer.Date; oldest.IsZero() || d.Before(oldest) {
				oldest = d
			}
		}
		if len(c.Commits) < perPage || len(commits) >= c.TotalCommits {
			break
		}
	}
	return commits, oldest, nil
}

// mergedInto pages through pull requests closed into branch, most recently
// updated first, and returns the merge-to-deploy wait and number of each
// whose merge commit is in shipped. A pull request merged no earlier than its merge
// commit was made, so paging stops once updates are older than that.
func mergedInto(ctx context.Context, get Getter, repo, branch string, shipped map[string]bool, oldest, deployedAt time.Time) ([]time.Duration, []int, error) {
	var waits []time.Duration
	var numbers []int
	seen := map[int]bool{}
	cutoff := oldest.Add(-time.Hour)
	for page := 1; page <= maxPullPages; page++ {
		var pulls []pull
		path := fmt.Sprintf("repos/%s/pulls?state=closed&base=%s&sort=updated&direction=desc&per_page=%d&page=%d",
			repo, url.QueryEscape(branch), perPage, page)
		if err := getJSON(ctx, get, path, &pulls); err != nil {
			return waits, numbers, err
		}
		for _, p := range pulls {
			if p.MergedAt == nil || seen[p.Number] || !shipped[strings.ToLower(p.MergeCommitSHA)] {
				continue
			}
			seen[p.Number] = true
			wait := deployedAt.Sub(*p.MergedAt)
			if wait < 0 {
				wait = 0
			}
			waits = append(waits, wait)
			numbers = append(numbers, p.Number)
		}
		if len(pulls) < perPage || pulls[len(pulls)-1].UpdatedAt.Before(cutoff) {
			break
		}
	}
	return waits, numbers, nil
}

func comparePath(repo, base, head string) string {
	return fmt.Sprintf("repos/%s/compare/%s...%s", repo, refPath(base), refPath(head))
}

func refPath(ref string) string {
	return strings.ReplaceAll(url.PathEscape(ref), "%2F", "/")
}

func getJSON(ctx context.Context, get Getter, path string, v any) error {
	body, err := get(ctx, path)
	if err != nil {
		return err
	}
	if err := json.Unmarshal(body, v); err != nil {
		return fmt.Errorf("github %s: %w", path, err)
	}
	return nil
}

// sameCommit allows a short SHA to match a long one by prefix.
func sameCommit(a, b string) bool {
	a, b = strings.ToLower(a), strings.ToLower(b)
	if len(a) > len(b) {
		a, b = b, a
	}
	return len(a) >= 7 && strings.HasPrefix(b, a)
}

// maxCompareFiles is the most files one GitHub compare lists; a compare that
// lists this many may have left some out.
const maxCompareFiles = 300

// ChangedFiles lists the paths, old and new, of the files GitHub's compare
// of base...head changed. It fails when the list may be cut short.
func ChangedFiles(ctx context.Context, get Getter, repo, base, head string) ([]string, error) {
	var c struct {
		Files []struct {
			Filename         string `json:"filename"`
			PreviousFilename string `json:"previous_filename"`
		} `json:"files"`
	}
	if err := getJSON(ctx, get, comparePath(repo, base, head)+"?per_page=1", &c); err != nil {
		return nil, err
	}
	if len(c.Files) >= maxCompareFiles {
		return nil, fmt.Errorf("github compare %s...%s lists %d files, which may be cut short", base, head, len(c.Files))
	}
	var files []string
	for _, f := range c.Files {
		files = append(files, f.Filename)
		if f.PreviousFilename != "" {
			files = append(files, f.PreviousFilename)
		}
	}
	return files, nil
}
