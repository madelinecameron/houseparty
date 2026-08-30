package brief

import (
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/fleet"
	"github.com/madelinecameron/houseparty/internal/poppybridge"
)

// A report that cannot see the fleet must say so. Silence here reads exactly
// like a fleet with nothing wrong, which is the one thing it must never do.
func TestComposeSaysWhenItCannotSee(t *testing.T) {
	d := Compose(Input{})

	if !strings.Contains(d.Subject, "unavailable") {
		t.Errorf("subject = %q, want it to say the state is unavailable", d.Subject)
	}
	if len(d.NeedsYou) != 1 || !strings.Contains(d.NeedsYou[0], "poppy") {
		t.Errorf("needs_you = %v, want one line naming poppy", d.NeedsYou)
	}
	if len(d.Handled) != 0 || len(d.HeadsUp) != 0 {
		t.Error("reported handled or heads-up items it could not have known")
	}
}

func TestSecretLinesLeadWithTheCount(t *testing.T) {
	findings := []poppybridge.Finding{
		{Repo: "alpha", Machine: "mac", Rule: "aws-key", Origin: "worktree", Path: "a.env", Line: 3},
		{Repo: "beta", Machine: "mac", Rule: "private-key", Origin: "stash", Path: "k.pem", Line: 1},
	}

	got := secretLines(findings)
	if len(got) == 0 {
		t.Fatal("no lines produced")
	}

	head := got[0]
	for _, want := range []string{"2 credentials", "2 repositories", "1 in a stash"} {
		if !strings.Contains(head, want) {
			t.Errorf("headline %q missing %q", head, want)
		}
	}

	// The buried one is worse and must be listed first: a credential in a stash
	// exists on one disk and no review will ever reach it.
	if !strings.Contains(got[1], "beta") {
		t.Errorf("first listed finding = %q, want the stash one", got[1])
	}
}

func TestSecretLinesCapTheList(t *testing.T) {
	var findings []poppybridge.Finding
	for i := 0; i < 40; i++ {
		findings = append(findings, poppybridge.Finding{
			Repo: "r", Machine: "m", Rule: "k", Origin: "worktree", Path: "p",
		})
	}

	got := secretLines(findings)
	if want := maxSecrets + 1; len(got) != want { // headline plus the cap
		t.Errorf("produced %d lines, want %d", len(got), want)
	}
	if !strings.Contains(got[0], "40 credentials") {
		t.Errorf("headline %q should still carry the full count", got[0])
	}
}

func TestSecretLinesEmptyIsSilent(t *testing.T) {
	if got := secretLines(nil); got != nil {
		t.Errorf("want no lines for no findings, got %v", got)
	}
}

func TestDriftLinesGroupByMachine(t *testing.T) {
	rep := &fleet.Report{Rows: []fleet.Row{
		{Machine: "box-a", Cells: []fleet.Cell{
			{Tool: "poppy", Want: "v2", Have: "v1", State: fleet.Behind},
			{Tool: "houseparty", Want: "v3", State: fleet.Missing},
			{Tool: "dashboard", Want: "v1", Have: "v1", State: fleet.OK},
		}},
		{Machine: "box-b", Cells: []fleet.Cell{
			{Tool: "poppy", Want: "v2", Have: "v2", State: fleet.OK},
		}},
	}}

	got := driftLines(rep)
	if len(got) != 1 {
		t.Fatalf("want one line for the one machine with drift, got %v", got)
	}
	for _, want := range []string{"box-a", "poppy v1", "wants v2", "houseparty nothing"} {
		if !strings.Contains(got[0], want) {
			t.Errorf("line %q missing %q", got[0], want)
		}
	}
	if strings.Contains(got[0], "box-b") || strings.Contains(got[0], "dashboard") {
		t.Errorf("line %q mentions something that is not drifting", got[0])
	}
}

func TestSubjectCountsThings(t *testing.T) {
	five := poppybridge.FleetTotals{Machines: 5}
	cases := []struct {
		needs int
		want  string
	}{
		{0, "nothing needs you"},
		{1, "1 thing needs you"},
		{4, "4 things need you"},
	}
	for _, tc := range cases {
		got := subject(five, tc.needs)
		if !strings.Contains(got, tc.want) {
			t.Errorf("subject(%d) = %q, want it to contain %q", tc.needs, got, tc.want)
		}
		if !strings.Contains(got, "5 machines") {
			t.Errorf("subject(%d) = %q, want the machine count", tc.needs, got)
		}
	}
}

// A quiet fleet still has something worth saying, otherwise the reader cannot
// tell a working fleet from a reporter that has stopped running.
func TestConvergedLineIsTheGoodNews(t *testing.T) {
	rep := &fleet.Report{Rows: []fleet.Row{
		{Machine: "a", Cells: []fleet.Cell{{State: fleet.OK}, {State: fleet.OK}}},
	}}
	got := convergedLine(rep)
	if len(got) != 1 || !strings.Contains(got[0], "2 tools") {
		t.Errorf("convergedLine = %v, want a line counting two tools", got)
	}
	if got := convergedLine(&fleet.Report{}); got != nil {
		t.Errorf("want nothing to report when nothing is on the contract, got %v", got)
	}
}
