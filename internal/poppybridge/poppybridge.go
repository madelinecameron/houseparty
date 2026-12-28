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
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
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
		Machine   string    `json:"machine"`
		Daemons   []Daemon  `json:"daemons"`
		Heartbeat time.Time `json:"heartbeat"`
	} `json:"Manifest"`

	// Stale is poppy's own judgement of the heartbeat (see poppy
	// docs/status-json.md). Nil means a poppy too old to say.
	Stale *bool `json:"stale"`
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
// half of fleet convergence, diffed against the workplace toolchain contract.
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
	Secrets  *secretReport     `json:"secrets"`
	Head     struct {
		Unborn bool `json:"unborn"`
	} `json:"head"`

	// AtRisk and Unpushed are poppy's judgements of this repository. Nil
	// means a poppy too old to say; then they are derived from the fields
	// above.
	AtRisk   *bool `json:"atRisk"`
	Unpushed *int  `json:"unpushed"`
}

// atRisk is whether the repository holds work that exists only on this
// machine, as poppy judges it.
func (r repo) atRisk() bool {
	if r.AtRisk != nil {
		return *r.AtRisk
	}
	return derivedAtRisk(r)
}

// unpushed is how many branches have commits no remote has, as poppy counts
// them.
func (r repo) unpushed() int {
	if r.Unpushed != nil {
		return *r.Unpushed
	}
	return derivedUnpushed(r)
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

// secretReport is poppy's credential scan for one repository.
type secretReport struct {
	Findings []Finding `json:"findings"`
}

// Finding is one credential poppy found somewhere it should not be.
//
// Origin is the field that matters and the reason this is worth surfacing at
// all: a hit in the worktree is careless, a hit in a stash or on a branch no
// remote has is content that exists on exactly one disk, which no pre-commit
// hook will ever see and no code review will ever reach.
type Finding struct {
	Machine string `json:"-"`
	Repo    string `json:"-"`
	Rule    string `json:"rule"`
	Origin  string `json:"origin"`
	Path    string `json:"path"`
	Line    int    `json:"line"`
}

// Secrets returns every credential finding across the fleet, machine and repo
// attached so a report can say where to go.
func (f *Fleet) Secrets() []Finding {
	var out []Finding
	for _, m := range f.Machines {
		for _, r := range m.Repos {
			if r.Secrets == nil {
				continue
			}
			for _, hit := range r.Secrets.Findings {
				hit.Machine = machineNameFor(m, r)
				hit.Repo = r.Name
				out = append(out, hit)
			}
		}
	}
	return out
}

// machineNameFor prefers the machine's own name and falls back to the one
// stamped on the repo, which is the only one present in older reports.
func machineNameFor(m machine, r repo) string {
	if n := m.name(); n != "" {
		return n
	}
	return r.Machine
}

// Stale reports machines poppy marks stale. For a poppy that does not say, it
// falls back to a heartbeat older than after.
//
// A machine that stops reporting looks exactly like a machine with nothing to
// say, which is the failure mode worth naming: every other signal about it goes
// quiet at the same moment and none of them is alarming on its own.
func (f *Fleet) Stale(after time.Duration) []string {
	cutoff := time.Now().Add(-after)
	var out []string
	for _, m := range f.Machines {
		// A machine that has never reported a heartbeat is running a poppy too
		// old to send one, not a machine that has gone away. Saying it is stale
		// would be a confident wrong answer.
		switch {
		case m.Stale != nil:
			if *m.Stale {
				out = append(out, m.name())
			}
		case m.Manifest.Heartbeat.IsZero():
		case m.Manifest.Heartbeat.Before(cutoff):
			out = append(out, m.name())
		}
	}
	sort.Strings(out)
	return out
}

// FleetTotals is the coarse state of the fleet, for a report that leads with
// numbers before it lists anything.
type FleetTotals struct {
	Machines int
	Repos    int
	Dirty    int
	Unpushed int
}

// Totals counts what a person would otherwise count by reading a table.
func (f *Fleet) Totals() FleetTotals {
	t := FleetTotals{Machines: len(f.Machines)}
	for _, m := range f.Machines {
		t.Repos += len(m.Repos)
		for _, r := range m.Repos {
			if r.Dirty.total() > 0 {
				t.Dirty++
			}
			if r.unpushed() > 0 {
				t.Unpushed++
			}
		}
	}
	return t
}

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
			if !r.atRisk() {
				continue
			}
			w.AtRisk = true
			w.DirtyFiles += r.Dirty.total()
			w.Unpushed += r.unpushed()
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

// derivedAtRisk and derivedUnpushed reproduce poppy's rules for a poppy
// that predates the atRisk and unpushed fields. A newer poppy's fields win.
func derivedAtRisk(r repo) bool {
	if r.Broken || r.Dirty.total() > 0 || r.Stashes > 0 || derivedUnpushed(r) > 0 {
		return true
	}
	return len(r.Remotes) == 0 && !r.Head.Unborn
}

func derivedUnpushed(r repo) int {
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

// recordTimeout bounds handing one deploy to poppy. poppy only writes a local
// file; its agent publishes it later.
const recordTimeout = 10 * time.Second

// RecordDeploy passes a deploy record to `poppy deploy-record` on stdin, which
// keeps it for poppy's agent to publish to the hub. Without poppy on PATH it
// does nothing.
func RecordDeploy(ctx context.Context, record any) error {
	if !Available() {
		return nil
	}
	data, err := json.Marshal(record)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, recordTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "poppy", "deploy-record")
	cmd.Stdin = bytes.NewReader(data)
	if out, err := cmd.CombinedOutput(); err != nil {
		if msg := strings.TrimSpace(string(out)); msg != "" {
			return fmt.Errorf("poppy deploy-record: %w: %s", err, msg)
		}
		return fmt.Errorf("poppy deploy-record: %w", err)
	}
	return nil
}

// MachineName is what poppy calls this machine: the `machine` field of its
// config, so a deploy record names the machine the same way the fleet does.
// Without a poppy config it falls back to the hostname, trimmed the way poppy
// trims it when it has no config either.
func MachineName() string {
	if name := configuredMachine(); name != "" {
		return name
	}
	h, err := os.Hostname()
	if err != nil {
		return ""
	}
	for _, suffix := range []string{".local", ".lan", ".home"} {
		h = strings.TrimSuffix(h, suffix)
	}
	return h
}

func configuredMachine() string {
	data, err := os.ReadFile(configPath())
	if err != nil {
		return ""
	}
	var cfg struct {
		Machine string `json:"machine"`
	}
	if json.Unmarshal(data, &cfg) != nil {
		return ""
	}
	return strings.TrimSpace(cfg.Machine)
}

// configPath mirrors where poppy reads its config.
func configPath() string {
	if p := os.Getenv("POPPY_CONFIG"); p != "" {
		return p
	}
	dir := os.Getenv("XDG_CONFIG_HOME")
	if dir == "" {
		home, err := os.UserHomeDir()
		if err != nil {
			return ""
		}
		dir = filepath.Join(home, ".config")
	}
	return filepath.Join(dir, "poppy", "config.json")
}

// deploysTimeout bounds `poppy deploys`, which fetches the hub first.
const deploysTimeout = 30 * time.Second

// Deploys runs `poppy deploys --json` for deploys newer than since and returns
// its output: a JSON array of deploy records from every machine, newest first.
// A poppy without the deploys command fails like any other error.
func Deploys(ctx context.Context, since time.Duration) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, deploysTimeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, "poppy", "deploys", "--json", "--since", since.String())
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		// An older poppy answers with its whole usage text; the first line
		// says what went wrong.
		msg, _, _ := strings.Cut(strings.TrimSpace(stderr.String()), "\n")
		if msg != "" {
			return nil, fmt.Errorf("poppy deploys: %w: %s", err, msg)
		}
		return nil, fmt.Errorf("poppy deploys: %w", err)
	}
	return out, nil
}
