// Package fleet reconciles the toolchain contract (workplace-protocols.yaml, intent) against
// what each machine actually reports installed (poppy, reality). It is the same
// three-part pattern houseparty already uses for prod services — declared state,
// observed state, drift report — pointed at the machines' own toolchain instead.
//
// Like reconcile, this package is pure: it takes already-gathered inputs and
// returns findings. Gathering (running poppy, reading Tailscale tags) lives in
// the caller so this stays trivially testable.
package fleet

import (
	"sort"
	"strconv"
	"strings"

	"github.com/madelinecameron/houseparty/internal/poppybridge"
	"github.com/madelinecameron/workplace-protocols/tools"
)

// State is the outcome of comparing one machine's installed tool against the
// contract.
type State int

const (
	// OK: installed version matches the contract.
	OK State = iota
	// Behind: installed version is older than the contract wants.
	Behind
	// Ahead: installed version is newer than the contract (edge machine, or a
	// bump that hasn't landed in the contract yet).
	Ahead
	// Differs: versions differ but aren't ordered (non-semver, pre-release).
	Differs
	// Missing: the tool should be here but isn't installed.
	Missing
	// Unknown: poppy didn't report a toolchain for this machine.
	Unknown
)

func (s State) String() string {
	switch s {
	case OK:
		return "ok"
	case Behind:
		return "behind"
	case Ahead:
		return "ahead"
	case Differs:
		return "differs"
	case Missing:
		return "missing"
	default:
		return "unknown"
	}
}

// Cell is one machine × tool result.
type Cell struct {
	Tool  string `json:"tool"`
	Want  string `json:"want"`
	Have  string `json:"have,omitempty"`
	State State  `json:"-"`
	// StateName mirrors State for JSON consumers.
	StateName string `json:"state"`
}

// Row is one machine's full toolchain reconciliation.
type Row struct {
	Machine string `json:"machine"`
	Cells   []Cell `json:"tools"`
	// Extras are daemons the machine reports that the contract doesn't mention
	// (informational — unmanaged tools, not drift).
	Extras []poppybridge.Daemon `json:"extras,omitempty"`
}

// Report is the whole fleet reconciliation.
type Report struct {
	Rows []Row `json:"machines"`
	// Contract echoes the tools the report was built against, for context.
	Contract []tools.Tool `json:"contract"`
}

// Converged reports whether every in-scope tool on every reporting machine is
// OK. Machines poppy couldn't report on don't count against convergence (their
// state is unknown, not failed).
func (r *Report) Converged() bool {
	for _, row := range r.Rows {
		for _, c := range row.Cells {
			if c.State == Behind || c.State == Missing || c.State == Differs {
				return false
			}
		}
	}
	return true
}

// Reconcile diffs the toolchain contract against each machine's installed
// tools. tagsOf returns a machine's Tailscale tags for `where` scoping; pass
// nil to skip scoping (every tool then expected on every machine).
func Reconcile(tc tools.Catalog, machines []poppybridge.MachineTools, tagsOf func(machine string) []string) *Report {
	rep := &Report{Contract: tc.Tools}

	for _, m := range machines {
		row := Row{Machine: m.Machine}
		have := index(m.Installed)
		matched := map[string]bool{}

		for _, tool := range tc.Tools {
			if !inScope(tool, tagsOf, m.Machine) {
				continue // not expected here; silently out of scope
			}
			cell := Cell{Tool: tool.Name, Want: tool.Version}
			d, ok := have[tool.Name]
			switch {
			case !m.Reported:
				cell.State = Unknown
			case !ok:
				cell.State = Missing
			default:
				matched[tool.Name] = true
				cell.Have = d.Version
				cell.State = compareState(tool.Version, d.Version)
			}
			cell.StateName = cell.State.String()
			row.Cells = append(row.Cells, cell)
		}

		for _, d := range m.Installed {
			if !matched[d.Name] && !inContract(tc, d.Name) {
				row.Extras = append(row.Extras, d)
			}
		}
		rep.Rows = append(rep.Rows, row)
	}

	sort.Slice(rep.Rows, func(i, j int) bool { return rep.Rows[i].Machine < rep.Rows[j].Machine })
	return rep
}

func index(ds []poppybridge.Daemon) map[string]poppybridge.Daemon {
	m := make(map[string]poppybridge.Daemon, len(ds))
	for _, d := range ds {
		m[d.Name] = d
	}
	return m
}

func inContract(tc tools.Catalog, name string) bool {
	for _, t := range tc.Tools {
		if t.Name == name {
			return true
		}
	}
	return false
}

// inScope reports whether a tool is expected on a machine. A tool with no Where
// is expected everywhere. Otherwise the machine must carry one of the tags; if
// tags can't be determined (tagsOf nil), an unscoped-anywhere tool is expected
// and a scoped tool is assumed in scope rather than silently dropped.
func inScope(t tools.Tool, tagsOf func(string) []string, machine string) bool {
	if len(t.Where) == 0 {
		return true
	}
	if tagsOf == nil {
		return true
	}
	tags := tagsOf(machine)
	for _, want := range t.Where {
		for _, have := range tags {
			if have == want {
				return true
			}
		}
	}
	return false
}

// compareState orders two versions. Equal → OK. Otherwise a best-effort semver
// comparison; unorderable pairs (pre-release, non-numeric) report Differs.
func compareState(want, have string) State {
	if want == have {
		return OK
	}
	c, ok := compareSemver(want, have)
	if !ok {
		return Differs
	}
	switch {
	case c > 0: // want > have
		return Behind
	case c < 0: // want < have
		return Ahead
	default:
		return OK
	}
}

// compareSemver compares dotted numeric versions with an optional leading "v".
// Returns (sign, true) where sign is +1 if a>b, -1 if a<b, 0 if equal. Returns
// (0, false) when either side isn't a plain numeric version (e.g. has a
// pre-release suffix) and can't be ordered confidently.
func compareSemver(a, b string) (int, bool) {
	ap, aok := parseVersion(a)
	bp, bok := parseVersion(b)
	if !aok || !bok {
		return 0, false
	}
	for i := 0; i < len(ap) || i < len(bp); i++ {
		var av, bv int
		if i < len(ap) {
			av = ap[i]
		}
		if i < len(bp) {
			bv = bp[i]
		}
		if av != bv {
			if av > bv {
				return 1, true
			}
			return -1, true
		}
	}
	return 0, true
}

func parseVersion(v string) ([]int, bool) {
	v = strings.TrimPrefix(strings.TrimSpace(v), "v")
	if v == "" {
		return nil, false
	}
	parts := strings.Split(v, ".")
	out := make([]int, 0, len(parts))
	for _, p := range parts {
		n, err := strconv.Atoi(p)
		if err != nil {
			return nil, false
		}
		out = append(out, n)
	}
	return out, true
}
