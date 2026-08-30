// Package brief composes the fleet's state into one report.
//
// The fleet already knows everything in here. poppy knows what is dirty,
// unpushed, and where credentials are sitting; the reconciler knows which
// machines are behind the contract. All of it is pull-only, so it is only known
// when somebody remembers to go and look, and the one thing that does push —
// an hourly alert saying "reported problems, see the log" — says so little that
// it teaches you to ignore it.
//
// The editorial decision is the whole job. Three buckets, and what goes where
// is the judgement a report exists to make:
//
//   - needs_you: someone has to act. Kept small on purpose; a list of twenty
//     things needing attention is a list of zero things needing attention.
//   - handled: what happened without you. This is what makes a quiet report
//     worth opening, and the difference between a working fleet and a silent one.
//   - heads_up: true, worth knowing, not worth doing anything about yet.
package brief

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/fleet"
	"github.com/madelinecameron/houseparty/internal/poppybridge"
)

// Digest is the DIGEST message body, matching the catalogue schema.
type Digest struct {
	Subject  string   `json:"subject"`
	Period   string   `json:"period,omitempty"`
	NeedsYou []string `json:"needs_you,omitempty"`
	Handled  []string `json:"handled,omitempty"`
	HeadsUp  []string `json:"heads_up,omitempty"`
	Links    []string `json:"links,omitempty"`
}

// Input is everything the report is composed from.
type Input struct {
	Report *fleet.Report      // contract vs installed; nil when poppy is unreachable
	Fleet  *poppybridge.Fleet // machine state; nil when poppy is unreachable
	Since  time.Time          // start of the period covered
	Now    time.Time
}

// maxSecrets bounds how many individual findings are listed. Past a handful the
// paths stop being the point and the count is the message — and a needs_you
// section of twenty lines is a needs_you section of zero lines.
const maxSecrets = 5

// Compose builds the digest.
func Compose(in Input) Digest {
	d := Digest{Period: period(in.Since, in.Now)}

	if in.Fleet == nil {
		// Say so rather than sending a cheerful empty report. A digest that
		// cannot see the fleet and does not mention it is worse than none:
		// it reads exactly like a fleet with nothing wrong.
		d.Subject = "Fleet — state unavailable"
		d.NeedsYou = []string{"poppy is not reachable, so nothing below could be checked"}
		return d
	}

	totals := in.Fleet.Totals()
	d.NeedsYou = append(d.NeedsYou, secretLines(in.Fleet.Secrets())...)
	d.NeedsYou = append(d.NeedsYou, driftLines(in.Report)...)
	d.NeedsYou = append(d.NeedsYou, staleLines(in.Fleet)...)

	d.Handled = append(d.Handled, convergedLine(in.Report)...)
	d.HeadsUp = append(d.HeadsUp, workLines(totals)...)

	d.Subject = subject(totals, len(d.NeedsYou))
	return d
}

// subject leads with the number that decides whether the rest gets read.
func subject(t poppybridge.FleetTotals, needs int) string {
	machines := plural(t.Machines, "machine", "machines")
	switch needs {
	case 0:
		return fmt.Sprintf("Fleet — %s, nothing needs you", machines)
	case 1:
		return fmt.Sprintf("Fleet — %s, 1 thing needs you", machines)
	default:
		return fmt.Sprintf("Fleet — %s, %d things need you", machines, needs)
	}
}

// buried reports whether a finding sits somewhere no hook and no review will
// ever reach: a stash, or a commit on a branch no remote has. Those exist on
// exactly one disk, which makes them worse than the same credential sitting in
// a working tree, and they are listed first for that reason.
func buried(origin string) bool {
	return origin != "worktree"
}

// secretLines reports credentials found where they should not be.
//
// A count first, then the worst few. Listing all forty would push everything
// else out of the section and make the report unreadable, which is the failure
// this section exists to prevent.
func secretLines(all []poppybridge.Finding) []string {
	if len(all) == 0 {
		return nil
	}

	repos := map[string]bool{}
	deep := 0
	for _, f := range all {
		repos[f.Repo] = true
		if buried(f.Origin) {
			deep++
		}
	}

	sort.Slice(all, func(i, j int) bool {
		// Buried findings first; then stable by repo and path so two runs over
		// unchanged state produce an identical report.
		if bi, bj := buried(all[i].Origin), buried(all[j].Origin); bi != bj {
			return bi
		}
		if all[i].Repo != all[j].Repo {
			return all[i].Repo < all[j].Repo
		}
		return all[i].Path < all[j].Path
	})

	headline := fmt.Sprintf("%s across %s",
		plural(len(all), "credential found", "credentials found"),
		plural(len(repos), "repository", "repositories"))
	if deep > 0 {
		headline += fmt.Sprintf(" — %d in a stash or unpushed commit, on one disk only", deep)
	}

	out := []string{headline}
	for i, f := range all {
		if i == maxSecrets {
			break
		}
		where := f.Path
		if f.Line > 0 {
			where = fmt.Sprintf("%s:%d", f.Path, f.Line)
		}
		out = append(out, fmt.Sprintf("   %s on %s — %s in %s (%s)",
			f.Repo, f.Machine, f.Rule, where, f.Origin))
	}
	return out
}

// driftLines names machines not running what the contract says they should.
func driftLines(r *fleet.Report) []string {
	if r == nil {
		return nil
	}
	byMachine := map[string][]string{}
	var order []string
	for _, row := range r.Rows {
		for _, cell := range row.Cells {
			switch cell.State {
			case fleet.Behind, fleet.Missing:
				if _, seen := byMachine[row.Machine]; !seen {
					order = append(order, row.Machine)
				}
				have := cell.Have
				if have == "" {
					have = "nothing"
				}
				byMachine[row.Machine] = append(byMachine[row.Machine],
					fmt.Sprintf("%s %s (wants %s)", cell.Tool, have, cell.Want))
			}
		}
	}

	out := make([]string, 0, len(order))
	for _, m := range order {
		out = append(out, fmt.Sprintf("%s is behind: %s", m, strings.Join(byMachine[m], ", ")))
	}
	return out
}

// StaleAfter is how long a machine may go without a heartbeat before it is
// worth mentioning. poppy scans every five minutes, so an hour is twelve missed
// turns — long enough that a slow scan or a reboot has not tripped it.
const StaleAfter = time.Hour

// staleLines names machines that have stopped reporting.
func staleLines(f *poppybridge.Fleet) []string {
	if f == nil {
		return nil
	}
	var out []string
	for _, m := range f.Stale(StaleAfter) {
		out = append(out, fmt.Sprintf("%s has not reported in over an hour", m))
	}
	return out
}

// convergedLine is the good news, and the reason a quiet report is still worth
// opening: it distinguishes "nothing wrong" from "nothing checked".
func convergedLine(r *fleet.Report) []string {
	if r == nil {
		return nil
	}
	ok := 0
	for _, row := range r.Rows {
		for _, cell := range row.Cells {
			if cell.State == fleet.OK {
				ok++
			}
		}
	}
	if ok == 0 {
		return nil
	}
	return []string{fmt.Sprintf("%s on the contract", plural(ok, "tool", "tools"))}
}

func workLines(t poppybridge.FleetTotals) []string {
	var out []string
	if t.Dirty > 0 {
		out = append(out, fmt.Sprintf("%s with uncommitted work", plural(t.Dirty, "tree", "trees")))
	}
	if t.Unpushed > 0 {
		out = append(out, fmt.Sprintf("%s with unpushed commits", plural(t.Unpushed, "repository", "repositories")))
	}
	return out
}

func period(since, now time.Time) string {
	if since.IsZero() {
		return ""
	}
	return fmt.Sprintf("since %s", since.Format("2006-01-02 15:04"))
}

func plural(n int, one, many string) string {
	if n == 1 {
		return fmt.Sprintf("%d %s", n, one)
	}
	return fmt.Sprintf("%d %s", n, many)
}
