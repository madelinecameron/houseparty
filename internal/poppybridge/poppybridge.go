// Package poppybridge reads fleet state from poppy — the workstation/code plane —
// so houseparty can answer a question neither tool can alone: is the source of
// what's running in prod stranded as uncommitted or unpushed work on some
// machine? It shells `poppy status --json` and correlates repositories by the
// shared repoId, then reports at-risk work per repository.
//
// The dependency is one-directional and optional: if poppy is not installed or
// not configured, callers degrade to Tier 1 (deployed-vs-tip drift) and note
// that the fleet could not be consulted.
package poppybridge

import (
	"context"
	"encoding/json"
	"fmt"
	"os/exec"
	"time"
)

// Available reports whether the poppy CLI is on PATH.
func Available() bool {
	_, err := exec.LookPath("poppy")
	return err == nil
}

// Fleet is the subset of `poppy status --json` houseparty consumes.
type Fleet struct {
	Machines []machine `json:"Machines"`
}

type machine struct {
	// Name identifies the machine. poppy names each repo with its host; the
	// machine object may also carry its own name/hostname. We accept any of
	// these and fall back to the repos' machine field (see machineName).
	Name     string   `json:"name"`
	Hostname string   `json:"hostname"`
	Repos    []repo   `json:"Repos"`
	Daemons  []Daemon `json:"daemons"`

	// poppy nests the per-machine record one level down, under "Manifest",
	// and names the host "machine" rather than "name". Reading only the flat
	// shape above left Daemons empty for every host, so `houseparty fleet`
	// showed HAVE as unknown across the board -- and still concluded the fleet
	// had converged, because unknown was not treated as a problem.
	//
	// Both shapes are accepted rather than replaced: a machine that has not
	// re-published since upgrading still reports through the flat fields.
	Manifest struct {
		Machine string   `json:"machine"`
		Daemons []Daemon `json:"daemons"`
	} `json:"Manifest"`
}

// daemons reports the published tool list from whichever shape poppy used.
func (m machine) daemons() []Daemon {
	if len(m.Manifest.Daemons) > 0 {
		return m.Manifest.Daemons
	}
	return m.Daemons
}

// Daemon is one fleet tool poppy reports as installed on a machine, from the
// capability block of its per-machine manifest. Absent until poppy publishes
// it — callers treat an empty Daemons list as "unknown", not "none installed".
type Daemon struct {
	Name    string `json:"name"`
	Version string `json:"version"`
	Role    string `json:"role,omitempty"`
}

// MachineTools is a machine's reported toolchain: its name and the daemons it
// publishes. Installed is nil (not empty) when poppy reported no capability
// data for that machine, so the reconciler can distinguish "nothing installed"
// from "poppy can't tell us".
type MachineTools struct {
	Machine   string
	Installed []Daemon
	Reported  bool // whether poppy published a daemon list at all
}

// machineName derives a stable name for the machine: its own name/hostname if
// set, else the machine field shared by its repos.
func (m machine) name() string {
	if m.Manifest.Machine != "" {
		return m.Manifest.Machine
	}
	if m.Name != "" {
		return m.Name
	}
	if m.Hostname != "" {
		return m.Hostname
	}
	for _, r := range m.Repos {
		if r.Machine != "" {
			return r.Machine
		}
	}
	return ""
}

// Installed returns each machine's reported toolchain. It is the actual-state
// half of fleet convergence, diffed against the fabric toolchain contract.
func (f *Fleet) Installed() []MachineTools {
	out := make([]MachineTools, 0, len(f.Machines))
	for _, m := range f.Machines {
		name := m.name()
		if name == "" {
			continue
		}
		out = append(out, MachineTools{
			Machine:   name,
			Installed: m.daemons(),
			Reported:  m.daemons() != nil,
		})
	}
	return out
}

// repo mirrors the fields of poppy's per-repository state document that bear on
// at-risk work. Unknown fields are ignored.
type repo struct {
	RepoID   string            `json:"repoId"`
	Machine  string            `json:"machine"`
	Name     string            `json:"name"`
	Remotes  map[string]string `json:"remotes"`
	Branches []branch          `json:"branches"`
	Dirty    dirty             `json:"dirty"`
	Stashes  int               `json:"stashes"`
	Broken   bool              `json:"broken"`
	Head     struct {
		Unborn bool `json:"unborn"`
	} `json:"head"`
}

type branch struct {
	SHA      string `json:"sha"`
	Upstream string `json:"upstream"`
	Ahead    int    `json:"ahead"`
}

type dirty struct {
	Staged    int `json:"staged"`
	Unstaged  int `json:"unstaged"`
	Untracked int `json:"untracked"`
	Unmerged  int `json:"unmerged"`
}

func (d dirty) total() int { return d.Staged + d.Unstaged + d.Untracked + d.Unmerged }

// WIP summarizes at-risk work for one repository across the fleet: work that
// exists in exactly one place (uncommitted, unpushed, stashed, or in a repo git
// can no longer read).
type WIP struct {
	RepoID     string   `json:"repo_id"`
	AtRisk     bool     `json:"at_risk"`
	Machines   []string `json:"machines,omitempty"` // machines carrying at-risk work
	DirtyFiles int      `json:"dirty_files,omitempty"`
	Unpushed   int      `json:"unpushed,omitempty"` // branches with commits no remote has
	Stashes    int      `json:"stashes,omitempty"`
}

// Load runs `poppy status --json` and parses the fleet. The timeout guards
// against poppy hanging on an unreachable peer; on timeout or any error the
// caller degrades to Tier 1.
func Load(timeout time.Duration) (*Fleet, error) {
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, "poppy", "status", "--json").Output()
	if err != nil {
		return nil, fmt.Errorf("poppy status --json: %w", err)
	}
	var f Fleet
	if err := json.Unmarshal(out, &f); err != nil {
		return nil, fmt.Errorf("parse poppy fleet: %w", err)
	}
	return &f, nil
}

// WIPFor aggregates at-risk work for a repoId across every machine. Returns nil
// when no machine has a checkout of that repository (poppy has never seen it).
func (f *Fleet) WIPFor(repoID string) *WIP {
	w := &WIP{RepoID: repoID}
	seen := false
	machines := map[string]bool{}
	for _, m := range f.Machines {
		for _, r := range m.Repos {
			if r.RepoID != repoID {
				continue
			}
			seen = true
			if !atRisk(r) {
				continue
			}
			w.AtRisk = true
			w.DirtyFiles += r.Dirty.total()
			w.Unpushed += unpushedBranches(r)
			w.Stashes += r.Stashes
			if !machines[r.Machine] {
				machines[r.Machine] = true
				w.Machines = append(w.Machines, r.Machine)
			}
		}
	}
	if !seen {
		return nil
	}
	return w
}

// atRisk mirrors poppy's own notion: work that exists in exactly one place.
func atRisk(r repo) bool {
	if r.Broken {
		return true
	}
	if r.Dirty.total() > 0 || r.Stashes > 0 {
		return true
	}
	if unpushedBranches(r) > 0 {
		return true
	}
	// A repo with commits but no remote at all is local-only.
	return len(r.Remotes) == 0 && !r.Head.Unborn
}

// unpushedBranches counts branches holding commits no remote has. A repo without
// a remote is handled by atRisk's local-only case, not counted per-branch.
func unpushedBranches(r repo) int {
	if len(r.Remotes) == 0 {
		return 0
	}
	n := 0
	for _, b := range r.Branches {
		if b.Ahead > 0 || (b.Upstream == "" && b.SHA != "") {
			n++
		}
	}
	return n
}
