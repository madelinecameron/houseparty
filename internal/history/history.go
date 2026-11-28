// Package history keeps a local, append-only log of deploys run from this
// machine, one JSON record per line.
package history

import (
	"bufio"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Record is one deploy of one service.
type Record struct {
	ID       string        `json:"id"`
	Time     time.Time     `json:"time"`
	Project  string        `json:"project"`
	Env      string        `json:"env"`
	Service  string        `json:"service"`
	Method   string        `json:"method"`
	Host     string        `json:"host,omitempty"`
	OK       bool          `json:"ok"`
	Error    string        `json:"error,omitempty"`
	Duration time.Duration `json:"duration_ns"`
	User     string        `json:"user,omitempty"`
	Machine  string        `json:"machine,omitempty"`
	Version  string        `json:"houseparty_version,omitempty"`

	// Repo and Branch are the service's declared source. Revision is the
	// commit read back from the service after a successful deploy; it is empty
	// when the service declares no way to read one or the read failed.
	Repo     string `json:"repo,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Revision string `json:"revision,omitempty"`

	// RolledBackTo is what a deploy with rollback tried to put back after its
	// health check failed: a commit or an image id. RolledBack is true when
	// that redeploy succeeded. Either way the deploy itself is not OK.
	RolledBackTo string `json:"rolled_back_to,omitempty"`
	RolledBack   bool   `json:"rolled_back,omitempty"`

	// Watch is set on a deploy run with --watch. The result arrives later as
	// a second record of kind KindWatch whose DeployID is this record's ID;
	// Join copies it back into Watch.
	Watch *Watch `json:"watch,omitempty"`

	// Kind is empty for a deploy and KindWatch for the result of a watch.
	// The fields below are only set on a watch record.
	Kind         string  `json:"kind,omitempty"`
	DeployID     string  `json:"deploy_id,omitempty"`
	Result       string  `json:"result,omitempty"`
	Reason       string  `json:"reason,omitempty"`
	WatchSeconds float64 `json:"duration_s,omitempty"`
}

// KindWatch marks a record that holds the result of a deploy's watch.
const KindWatch = "watch"

// Watch states. A deploy is recorded as WatchWatching; Join turns it into
// WatchDone when its watch record exists, or WatchUnfinished once Until has
// passed without one.
const (
	WatchWatching   = "watching"
	WatchDone       = "done"
	WatchUnfinished = "did_not_finish"
)

// Watch results, as a watch record and the --notify message carry them.
const (
	ResultPassed         = "passed"
	ResultFailed         = "failed"
	ResultRolledBack     = "rolled_back"
	ResultRollbackFailed = "rollback_failed"
	ResultInconclusive   = "inconclusive"
)

// Watch is a deploy's watch: its state, when its window ends, and, once
// joined with its watch record, the result.
type Watch struct {
	State  string    `json:"state"`
	Until  time.Time `json:"until"`
	Result string    `json:"result,omitempty"`
	Reason string    `json:"reason,omitempty"`
}

// IsWatch reports whether r holds a watch result rather than a deploy.
func (r Record) IsWatch() bool { return r.Kind == KindWatch }

// Outcome is ok, failed, or rolled_back for a failed deploy that was
// replaced by what ran before.
func (r Record) Outcome() string {
	switch {
	case r.OK:
		return "ok"
	case r.RolledBack:
		return "rolled_back"
	default:
		return "failed"
	}
}

// NewID derives a record's id from when, where and what was deployed, so the
// same deploy always gets the same id wherever it is copied to.
func NewID(r Record) string {
	key := r.Time.UTC().Format(time.RFC3339Nano) + "|" + r.Machine + "|" + r.Project + "/" + r.Env + "/" + r.Service
	if r.Kind != "" {
		key += "|" + r.Kind
	}
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:8])
}

// Path is the log file inside a houseparty config dir.
func Path(configDir string) string {
	return filepath.Join(configDir, "deploys.jsonl")
}

// Append writes r to the end of the log at path, creating it if needed.
func Append(path string, r Record) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	line, err := json.Marshal(r)
	if err != nil {
		return err
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	if _, err := f.Write(append(line, '\n')); err != nil {
		f.Close()
		return err
	}
	return f.Close()
}

// Read returns every record in the log, oldest first. A missing log is empty.
// A line that does not parse is skipped and counted in skipped, so one torn
// write does not hide the rest of the history.
func Read(path string) (records []Record, skipped int, err error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, err
	}
	defer f.Close()
	sc := bufio.NewScanner(f)
	sc.Buffer(make([]byte, 64*1024), 1024*1024)
	for sc.Scan() {
		if len(sc.Bytes()) == 0 {
			continue
		}
		var r Record
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			skipped++
			continue
		}
		records = append(records, r)
	}
	if err := sc.Err(); err != nil {
		return records, skipped, fmt.Errorf("read %s: %w", path, err)
	}
	return records, skipped, nil
}

// Filter narrows records. Empty fields match anything.
type Filter struct {
	Project, Env, Service string
	Since                 time.Time
	FailedOnly            bool
}

func (f Filter) Match(r Record) bool {
	switch {
	case f.Project != "" && r.Project != f.Project,
		f.Env != "" && r.Env != f.Env,
		f.Service != "" && r.Service != f.Service,
		!f.Since.IsZero() && r.Time.Before(f.Since),
		f.FailedOnly && !r.Failed():
		return false
	}
	return true
}

// Join drops watch records from records and copies each one's result into
// the Watch of the deploy it belongs to. A deploy still watching after its
// window, at, is marked WatchUnfinished: it is never shown as passed.
func Join(records []Record, at time.Time) []Record {
	results := map[string]Record{}
	for _, r := range records {
		if r.IsWatch() && r.DeployID != "" {
			results[r.DeployID] = r
		}
	}
	out := make([]Record, 0, len(records))
	for _, r := range records {
		if r.IsWatch() {
			continue
		}
		if r.Watch != nil {
			w := *r.Watch
			if res, ok := results[r.ID]; ok {
				w.State, w.Result, w.Reason = WatchDone, res.Result, res.Reason
			} else if w.State == WatchWatching && at.After(w.Until) {
				w.State = WatchUnfinished
			}
			r.Watch = &w
		}
		out = append(out, r)
	}
	return out
}

// Failed reports whether a deploy, joined with its watch, did not end well:
// the deploy failed, or its watch ended in anything but passed.
func (r Record) Failed() bool {
	if !r.OK {
		return true
	}
	if r.Watch == nil {
		return false
	}
	return r.Watch.State == WatchUnfinished || (r.Watch.State == WatchDone && r.Watch.Result != ResultPassed)
}
