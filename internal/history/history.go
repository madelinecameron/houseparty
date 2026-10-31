// Package history keeps a local, append-only log of deploys run from this
// machine, one JSON record per line.
package history

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"
)

// Record is one deploy of one service.
type Record struct {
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
		f.FailedOnly && r.OK:
		return false
	}
	return true
}
