package poppybridge

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// A fleet document shaped like `poppy status --json`: two machines, one repo
// correlated across both by repoId. laptop has uncommitted + unpushed work;
// devbox has it clean.
const fleetJSON = `{
  "Machines": [
    {
      "Repos": [
        {"repoId":"abc123","machine":"laptop","name":"acme",
         "remotes":{"origin":"git@github.com:example-org/acme.git"},
         "branches":[{"sha":"deadbeef","upstream":"origin/main","ahead":2}],
         "dirty":{"staged":1,"unstaged":1,"untracked":0,"unmerged":0},
         "stashes":1},
        {"repoId":"other","machine":"laptop","name":"unrelated",
         "remotes":{"origin":"git@github.com:example-org/unrelated.git"},
         "dirty":{"staged":0,"unstaged":0,"untracked":0,"unmerged":0}}
      ]
    },
    {
      "Repos": [
        {"repoId":"abc123","machine":"devbox","name":"acme",
         "remotes":{"origin":"git@github.com:example-org/acme.git"},
         "branches":[{"sha":"deadbeef","upstream":"origin/main","ahead":0}],
         "dirty":{"staged":0,"unstaged":0,"untracked":0,"unmerged":0}}
      ]
    }
  ]
}`

func parseFleet(t *testing.T) *Fleet {
	t.Helper()
	var f Fleet
	if err := json.Unmarshal([]byte(fleetJSON), &f); err != nil {
		t.Fatal(err)
	}
	return &f
}

func TestWIPForAggregatesAcrossMachines(t *testing.T) {
	w := parseFleet(t).WIPFor("abc123")
	if w == nil || !w.AtRisk {
		t.Fatalf("expected at-risk WIP, got %+v", w)
	}
	if w.DirtyFiles != 2 {
		t.Errorf("dirty files = %d, want 2", w.DirtyFiles)
	}
	if w.Unpushed != 1 {
		t.Errorf("unpushed = %d, want 1", w.Unpushed)
	}
	if w.Stashes != 1 {
		t.Errorf("stashes = %d, want 1", w.Stashes)
	}
	// Only the machine actually carrying at-risk work is listed (laptop, not the
	// clean devbox checkout).
	if len(w.Machines) != 1 || w.Machines[0] != "laptop" {
		t.Errorf("machines = %v, want [laptop]", w.Machines)
	}
}

func TestWIPForUnknownRepoReturnsNil(t *testing.T) {
	if w := parseFleet(t).WIPFor("nope"); w != nil {
		t.Errorf("expected nil for a repo poppy has never seen, got %+v", w)
	}
}

func TestWIPForCleanRepoNotAtRisk(t *testing.T) {
	// A repo present but clean everywhere is seen (non-nil) but not at risk.
	const clean = `{"Machines":[{"Repos":[
	  {"repoId":"clean","machine":"devbox","remotes":{"origin":"x"},
	   "branches":[{"sha":"a","upstream":"origin/main","ahead":0}],
	   "dirty":{"staged":0,"unstaged":0,"untracked":0,"unmerged":0}}]}]}`
	var f Fleet
	if err := json.Unmarshal([]byte(clean), &f); err != nil {
		t.Fatal(err)
	}
	w := f.WIPFor("clean")
	if w == nil {
		t.Fatal("a seen repo should return a non-nil WIP")
	}
	if w.AtRisk {
		t.Errorf("a clean repo must not be at risk: %+v", w)
	}
}

func TestLocalOnlyRepoIsAtRisk(t *testing.T) {
	// No remotes and a committed head => local-only, stranded on one machine.
	const localOnly = `{"Machines":[{"Repos":[
	  {"repoId":"lo","machine":"laptop","remotes":{},
	   "branches":[{"sha":"a"}],
	   "dirty":{"staged":0,"unstaged":0,"untracked":0,"unmerged":0},
	   "head":{"unborn":false}}]}]}`
	var f Fleet
	if err := json.Unmarshal([]byte(localOnly), &f); err != nil {
		t.Fatal(err)
	}
	w := f.WIPFor("lo")
	if w == nil || !w.AtRisk {
		t.Fatalf("a remoteless repo with commits is at risk, got %+v", w)
	}
	// Local-only is not an unpushed-branch count (that needs a remote).
	if w.Unpushed != 0 {
		t.Errorf("local-only should not count unpushed branches, got %d", w.Unpushed)
	}
}

func TestInstalledParsesDaemonsAndName(t *testing.T) {
	const doc = `{"Machines":[
	  {"name":"devbox","daemons":[
	     {"name":"poppy","version":"v1.4.2","role":"agent"},
	     {"name":"houseparty","version":"v0.9.0"}],
	   "Repos":[{"repoId":"x","machine":"devbox"}]},
	  {"Repos":[{"repoId":"y","machine":"laptop"}]}
	]}`
	var f Fleet
	if err := json.Unmarshal([]byte(doc), &f); err != nil {
		t.Fatal(err)
	}
	got := f.Installed()
	if len(got) != 2 {
		t.Fatalf("machines = %d, want 2", len(got))
	}
	// devbox published daemons.
	dev := got[0]
	if dev.Machine != "devbox" || !dev.Reported || len(dev.Installed) != 2 {
		t.Fatalf("devbox = %+v", dev)
	}
	if dev.Installed[0].Name != "poppy" || dev.Installed[0].Version != "v1.4.2" {
		t.Errorf("devbox daemon[0] = %+v", dev.Installed[0])
	}
	// laptop has no daemon block: name derived from repos, Reported=false.
	lap := got[1]
	if lap.Machine != "laptop" {
		t.Errorf("laptop name = %q (should fall back to repo machine field)", lap.Machine)
	}
	if lap.Reported {
		t.Error("laptop reported no daemons; Reported must be false")
	}
}

func TestMachineNameReadsPoppyConfig(t *testing.T) {
	path := filepath.Join(t.TempDir(), "config.json")
	if err := os.WriteFile(path, []byte(`{"machine":"laptop","roots":["~/code"]}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POPPY_CONFIG", path)
	if got := MachineName(); got != "laptop" {
		t.Errorf("MachineName() = %q, want laptop", got)
	}
}

func TestMachineNameFindsConfigUnderXDG(t *testing.T) {
	dir := t.TempDir()
	if err := os.MkdirAll(filepath.Join(dir, "poppy"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "poppy", "config.json"), []byte(`{"machine":"example-workstation"}`), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("POPPY_CONFIG", "")
	t.Setenv("XDG_CONFIG_HOME", dir)
	if got := MachineName(); got != "example-workstation" {
		t.Errorf("MachineName() = %q, want example-workstation", got)
	}
}

func TestMachineNameFallsBackToHostname(t *testing.T) {
	t.Setenv("POPPY_CONFIG", filepath.Join(t.TempDir(), "missing.json"))
	h, err := os.Hostname()
	if err != nil {
		t.Skip(err)
	}
	want := strings.TrimSuffix(strings.TrimSuffix(strings.TrimSuffix(h, ".local"), ".lan"), ".home")
	if got := MachineName(); got != want {
		t.Errorf("MachineName() = %q, want %q", got, want)
	}
}

func TestDeploysAsksPoppyForJSON(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\necho \"$*\" > \"$0.args\"\necho '[]'\n"
	if err := os.WriteFile(filepath.Join(dir, "poppy"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	out, err := Deploys(context.Background(), 72*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(out)) != "[]" {
		t.Errorf("out = %q", out)
	}
	args, _ := os.ReadFile(filepath.Join(dir, "poppy.args"))
	if got := strings.TrimSpace(string(args)); got != "deploys --json --since 72h0m0s" {
		t.Errorf("args = %q", got)
	}
}

func TestDeploysReportsPoppysComplaint(t *testing.T) {
	dir := t.TempDir()
	script := "#!/bin/sh\necho 'poppy: unknown command \"deploys\"' >&2\necho >&2\necho 'usage text' >&2\nexit 2\n"
	if err := os.WriteFile(filepath.Join(dir, "poppy"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir)
	if _, err := Deploys(context.Background(), time.Hour); err == nil || !strings.Contains(err.Error(), `unknown command "deploys"`) || strings.Contains(err.Error(), "usage") {
		t.Errorf("err = %v", err)
	}
}

// poppy's judgements win over anything houseparty could derive. Each repo
// below says the opposite of what its raw fields would give.
const judgedFleetJSON = `{"Machines":[
  {"Manifest":{"machine":"laptop","heartbeat":"2020-01-01T00:00:00Z"},"stale":false,"atRisk":1,"unpushed":1,
   "Repos":[
    {"repoId":"r1","machine":"laptop","remotes":{"origin":"x"},
     "branches":[{"sha":"a","upstream":"origin/main","ahead":0}],
     "dirty":{"staged":0,"unstaged":0,"untracked":0,"unmerged":0},
     "atRisk":true,"unpushed":3},
    {"repoId":"r2","machine":"laptop","remotes":{"origin":"x"},
     "dirty":{"staged":4,"unstaged":0,"untracked":0,"unmerged":0},
     "atRisk":false,"unpushed":0}]},
  {"Manifest":{"machine":"devbox","heartbeat":"2999-01-01T00:00:00Z"},"stale":true,"Repos":[]}
]}`

func TestPoppysJudgementsWin(t *testing.T) {
	var f Fleet
	if err := json.Unmarshal([]byte(judgedFleetJSON), &f); err != nil {
		t.Fatal(err)
	}
	if w := f.WIPFor("r1"); w == nil || !w.AtRisk || w.Unpushed != 3 {
		t.Errorf("r1 = %+v, want at risk with 3 unpushed from poppy", w)
	}
	if w := f.WIPFor("r2"); w == nil || w.AtRisk {
		t.Errorf("r2 = %+v, want not at risk because poppy says so", w)
	}
	if got := f.Totals(); got.Unpushed != 1 || got.Dirty != 1 {
		t.Errorf("totals = %+v, want 1 unpushed (poppy) and 1 dirty", got)
	}
	if got := f.Stale(time.Hour); len(got) != 1 || got[0] != "devbox" {
		t.Errorf("stale = %v, want [devbox] from poppy's flags", got)
	}
}

func TestOlderPoppyFallsBackToDerivedRules(t *testing.T) {
	f := parseFleet(t)
	if w := f.WIPFor("abc123"); w == nil || !w.AtRisk || w.Unpushed != 1 {
		t.Errorf("abc123 = %+v, want derived at risk with 1 unpushed", w)
	}
	const old = `{"Machines":[{"Manifest":{"machine":"m","heartbeat":"2020-01-01T00:00:00Z"},"Repos":[]}]}`
	var g Fleet
	if err := json.Unmarshal([]byte(old), &g); err != nil {
		t.Fatal(err)
	}
	if got := g.Stale(time.Hour); len(got) != 1 || got[0] != "m" {
		t.Errorf("stale = %v, want [m] from the heartbeat", got)
	}
}
