package fleet

import (
	"testing"

	"github.com/madelinecameron/houseparty/internal/poppybridge"
	"github.com/madelinecameron/workplace-protocols/tools"
)

func contract(entries ...tools.Tool) tools.Catalog {
	return tools.Catalog{Channel: "stable", Tools: entries}
}

func cellFor(row Row, tool string) (Cell, bool) {
	for _, c := range row.Cells {
		if c.Tool == tool {
			return c, true
		}
	}
	return Cell{}, false
}

func rowFor(rep *Report, machine string) (Row, bool) {
	for _, r := range rep.Rows {
		if r.Machine == machine {
			return r, true
		}
	}
	return Row{}, false
}

func TestReconcileStates(t *testing.T) {
	tc := contract(
		tools.Tool{Name: "poppy", Version: "v1.4.2"},
		tools.Tool{Name: "houseparty", Version: "v0.9.0"},
		tools.Tool{Name: "dashboard", Version: "v0.5.0"},
	)
	machines := []poppybridge.MachineTools{{
		Machine:  "laptop",
		Reported: true,
		Installed: []poppybridge.Daemon{
			{Name: "poppy", Version: "v1.4.0"},      // behind
			{Name: "houseparty", Version: "v0.9.0"}, // ok
			// dashboard missing
		},
	}}

	rep := Reconcile(tc, machines, nil)
	row, ok := rowFor(rep, "laptop")
	if !ok {
		t.Fatal("no laptop row")
	}
	if c, _ := cellFor(row, "poppy"); c.State != Behind {
		t.Errorf("poppy state = %v, want behind", c.State)
	}
	if c, _ := cellFor(row, "houseparty"); c.State != OK {
		t.Errorf("houseparty state = %v, want ok", c.State)
	}
	if c, _ := cellFor(row, "dashboard"); c.State != Missing {
		t.Errorf("dashboard state = %v, want missing", c.State)
	}
	if rep.Converged() {
		t.Error("expected not converged")
	}
}

func TestReconcileConvergedAndAhead(t *testing.T) {
	tc := contract(tools.Tool{Name: "poppy", Version: "v1.4.2"})
	machines := []poppybridge.MachineTools{
		{Machine: "a", Reported: true, Installed: []poppybridge.Daemon{{Name: "poppy", Version: "v1.4.2"}}},
		{Machine: "b", Reported: true, Installed: []poppybridge.Daemon{{Name: "poppy", Version: "v1.5.0"}}}, // ahead
	}
	rep := Reconcile(tc, machines, nil)
	// Ahead is not drift for convergence purposes (edge machines are fine).
	if !rep.Converged() {
		t.Error("ahead-only fleet should count as converged")
	}
	rb, _ := rowFor(rep, "b")
	if c, _ := cellFor(rb, "poppy"); c.State != Ahead {
		t.Errorf("b poppy state = %v, want ahead", c.State)
	}
}

func TestUnknownWhenPoppyDidntReport(t *testing.T) {
	tc := contract(tools.Tool{Name: "poppy", Version: "v1.4.2"})
	machines := []poppybridge.MachineTools{{Machine: "a", Reported: false}}
	rep := Reconcile(tc, machines, nil)
	row, _ := rowFor(rep, "a")
	if c, _ := cellFor(row, "poppy"); c.State != Unknown {
		t.Errorf("state = %v, want unknown", c.State)
	}
	// Unknown must not fail convergence — poppy simply can't tell us.
	if !rep.Converged() {
		t.Error("unknown-only fleet should not count as drift")
	}
}

func TestWhereScopingByTag(t *testing.T) {
	tc := contract(
		tools.Tool{Name: "dashboard", Version: "v0.5.0", Where: []string{"tag:infra"}},
	)
	machines := []poppybridge.MachineTools{
		{Machine: "devbox", Reported: true, Installed: []poppybridge.Daemon{{Name: "dashboard", Version: "v0.5.0"}}},
		{Machine: "laptop", Reported: true, Installed: nil}, // not the infra machine
	}
	tags := map[string][]string{"devbox": {"tag:infra"}, "laptop": {"tag:workstation"}}
	rep := Reconcile(tc, machines, func(m string) []string { return tags[m] })

	dev, _ := rowFor(rep, "devbox")
	if _, ok := cellFor(dev, "dashboard"); !ok {
		t.Error("dashboard should be in scope on the infra machine")
	}
	lap, _ := rowFor(rep, "laptop")
	if _, ok := cellFor(lap, "dashboard"); ok {
		t.Error("dashboard should be out of scope on a machine without the infra tag")
	}
	if !rep.Converged() {
		t.Error("laptop lacking an out-of-scope tool is not drift")
	}
}

func TestExtrasAreReportedNotDrift(t *testing.T) {
	tc := contract(tools.Tool{Name: "poppy", Version: "v1.4.2"})
	machines := []poppybridge.MachineTools{{
		Machine:  "a",
		Reported: true,
		Installed: []poppybridge.Daemon{
			{Name: "poppy", Version: "v1.4.2"},
			{Name: "some-daemon", Version: "v2.0.0"},
		},
	}}
	rep := Reconcile(tc, machines, nil)
	row, _ := rowFor(rep, "a")
	if len(row.Extras) != 1 || row.Extras[0].Name != "some-daemon" {
		t.Errorf("extras = %v, want [some-daemon]", row.Extras)
	}
	if !rep.Converged() {
		t.Error("an unmanaged extra tool is informational, not drift")
	}
}

func TestCompareSemver(t *testing.T) {
	cases := []struct {
		want, have string
		state      State
	}{
		{"v1.2.3", "v1.2.3", OK},
		{"1.2.3", "v1.2.3", OK}, // leading v optional
		{"v1.4.2", "v1.4.0", Behind},
		{"v1.4.0", "v1.5.0", Ahead},
		{"v1.2.0", "v1.2", OK}, // 1.2 == 1.2.0
		{"v1.0.0", "v1.0.0-rc1", Differs},
	}
	for _, tc := range cases {
		if got := compareState(tc.want, tc.have); got != tc.state {
			t.Errorf("compareState(%q,%q) = %v, want %v", tc.want, tc.have, got, tc.state)
		}
	}
}
