// Package preview evaluates disposable environment lifecycle policy.
package preview

import (
	"fmt"
	"path/filepath"
	"sort"
	"time"

	"github.com/madelinecameron/houseparty/internal/registry"
)

// State is the lifecycle state reported to operators and automation.
type State string

const (
	StateActive  State = "active"
	StateExpired State = "expired"
)

// Entry is one declared preview with its evaluated state.
type Entry struct {
	Project   string    `json:"project"`
	Env       string    `json:"env"`
	ExpiresAt time.Time `json:"expires_at"`
	State     State     `json:"state"`
	AutoReap  bool      `json:"auto_reap"`
	Argv      []string  `json:"reap_argv,omitempty"`
	Dir       string    `json:"reap_dir,omitempty"`
	Manifest  string    `json:"manifest"`
}

func (e Entry) Key() string { return e.Project + "/" + e.Env }

// List evaluates every preview in a validated registry at now.
func List(reg *registry.Registry, now time.Time) ([]Entry, error) {
	entries := make([]Entry, 0)
	for _, env := range reg.Envs {
		if env.Lifecycle == nil || env.Lifecycle.Kind != "preview" {
			continue
		}
		expires, err := time.Parse(time.RFC3339, env.Lifecycle.ExpiresAt)
		if err != nil {
			return nil, fmt.Errorf("%s: invalid expiry: %w", env.Key(), err)
		}
		entry := Entry{
			Project: env.Project, Env: env.Env, ExpiresAt: expires,
			State: StateActive, AutoReap: env.Lifecycle.AutoReap, Manifest: env.SourceFile,
		}
		if !now.Before(expires) {
			entry.State = StateExpired
		}
		if env.Lifecycle.Reap != nil {
			entry.Argv = append([]string(nil), env.Lifecycle.Reap.Argv...)
			entry.Dir = env.Lifecycle.Reap.Dir
			if entry.Dir != "" && !filepath.IsAbs(entry.Dir) {
				entry.Dir = filepath.Join(reg.Root, entry.Dir)
			}
		}
		entries = append(entries, entry)
	}
	sort.Slice(entries, func(i, j int) bool {
		if !entries[i].ExpiresAt.Equal(entries[j].ExpiresAt) {
			return entries[i].ExpiresAt.Before(entries[j].ExpiresAt)
		}
		return entries[i].Key() < entries[j].Key()
	})
	return entries, nil
}

// Expired returns previews whose expiry has passed. Bulk mode additionally
// requires auto_reap; a named operator action may select an expired manual row.
func Expired(entries []Entry, autoOnly bool) []Entry {
	out := make([]Entry, 0)
	for _, entry := range entries {
		if entry.State != StateExpired || (autoOnly && !entry.AutoReap) {
			continue
		}
		out = append(out, entry)
	}
	return out
}
