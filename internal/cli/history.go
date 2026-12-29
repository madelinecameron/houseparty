package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/provenance"
	"github.com/madelinecameron/houseparty/internal/ui"
)

var cmdHistory = &Command{
	Name:  "history",
	Args:  "[project] [env] [service]",
	Short: "Show past deploys on this machine, newest first",
	Long: `List the deploys 'houseparty deploy' has run, across every project, newest
first. Each deploy is appended to ~/.houseparty/deploys.jsonl when it finishes. Dry runs are never recorded.

  houseparty history
  houseparty history acme prod
  houseparty history acme/prod/web
  houseparty history --since 7d --failed
  houseparty history -n 50 --json
  houseparty history --local
  houseparty history acme/prod/web --recovery 9f2c1d7a0b3e4f51
  houseparty history acme prod web --recovery 9f2c1d7a0b3e4f51 --operator report.json --json

--recovery shows the recovery timeline of one exact deploy of one service:
its deploy, watch and rollback, the attempt before it, later deploys and any evidence in a saved report.
Service
restoration and permanent repair are shown apart. A source that could not be
read is listed as unavailable.

Flags:
  -n <count>      show at most this many (default 20, 0 for all)
  --since <age>   only deploys newer than this: 36h, 7d, or a date (2026-10-01)
  --failed        only deploys that failed
  --local         read this machine's log (the default)
  --recovery <id> the recovery timeline of this deploy; needs project, env and service
  --operator <f>  with --recovery, read Operator evidence from this saved report`,
	Run: runHistory,
}

func runHistory(ctx *Context, args []string) error {
	failed := popFlag(&args, "--failed")
	popFlag(&args, "--local")
	sinceArg := popStringFlag(&args, "--since")
	limitArg := popStringFlag(&args, "-n")
	recovery := popStringFlag(&args, "--recovery")
	operatorPath := popStringFlag(&args, "--operator")
	args = splitRefArgs(args)
	if len(args) > 3 {
		return fmt.Errorf("usage: houseparty history [project] [env] [service]")
	}
	if recovery != "" && len(args) != 3 {
		return fmt.Errorf("--recovery needs the exact project, env and service")
	}
	if operatorPath != "" && recovery == "" {
		return fmt.Errorf("--operator needs --recovery")
	}

	limit := 20
	if limitArg != "" {
		n, err := strconv.Atoi(limitArg)
		if err != nil || n < 0 {
			return fmt.Errorf("-n wants a count, got %q", limitArg)
		}
		limit = n
	}
	f := history.Filter{FailedOnly: failed}
	if sinceArg != "" {
		since, err := parseSince(sinceArg, now(ctx))
		if err != nil {
			return err
		}
		f.Since = since
	}
	for i, p := range []*string{&f.Project, &f.Env, &f.Service} {
		if i < len(args) {
			*p = args[i]
		}
	}

	path := history.Path(config.ConfigDir())
	all, skipped, err := history.Read(path)
	if err != nil {
		return err
	}
	if skipped > 0 {
		fmt.Fprintln(ctx.Err, ui.Warn(fmt.Sprintf("skipped %d unreadable line(s) in %s", skipped, path)))
	}

	source := path
	all = history.Join(all, now(ctx))
	if recovery != "" {
		return runRecovery(ctx, recovery, operatorPath, f, all)
	}
	var picked []history.Record
	for i := len(all) - 1; i >= 0; i-- {
		if f.Match(all[i]) {
			picked = append(picked, all[i])
			if limit > 0 && len(picked) == limit {
				break
			}
		}
	}

	if ctx.JSON {
		if picked == nil {
			picked = []history.Record{}
		}
		return ctx.writeJSON(picked)
	}
	if len(picked) == 0 {
		what := "no deploys recorded"
		if len(args) > 0 {
			what = "no deploys of " + strings.Join(args, "/") + " recorded"
		}
		fmt.Fprintln(ctx.Out, ui.Dim(what+" ("+source+")"))
		return nil
	}

	t := ui.NewTable("WHEN", "PROJECT", "ENV", "SERVICE", "METHOD", "RESULT", "REVISION", "TOOK", "BY")
	for _, r := range picked {
		result := deployResult(r)
		t.Row(r.Time.Local().Format("2006-01-02 15:04"), r.Project, r.Env, r.Service,
			r.Method, result, revision(r), r.Duration.Round(time.Second).String(), by(r))
	}
	t.Render(ctx.Out)
	return nil
}

// deployResult is the RESULT column: the deploy's outcome and, for a deploy
// run with --watch, how its watch went.
func deployResult(r history.Record) string {
	switch r.Outcome() {
	case "rolled_back":
		return ui.Yellow("rolled back")
	case "failed":
		return ui.Red("failed")
	}
	w := r.Watch
	if w == nil {
		return ui.Green("ok")
	}
	switch w.State {
	case history.WatchWatching:
		return ui.Dim("watching")
	case history.WatchUnfinished:
		return ui.Yellow("watch did not finish")
	}
	switch w.Result {
	case history.ResultPassed:
		return ui.Green("watch passed")
	case history.ResultRolledBack:
		return ui.Yellow("watch rolled back")
	case history.ResultRollbackFailed:
		return ui.Red("watch: rollback failed")
	case history.ResultFailed:
		return ui.Red("watch failed")
	}
	return ui.Yellow("watch inconclusive")
}

// splitRefArgs lets a filter arrive as one project/env/service ref, or as one
// quoted "project env" argument, as well as separate words.
func splitRefArgs(args []string) []string {
	var out []string
	for _, a := range args {
		out = append(out, strings.FieldsFunc(a, func(r rune) bool { return r == '/' || unicode.IsSpace(r) })...)
	}
	return out
}

func revision(r history.Record) string {
	if r.Revision == "" {
		return ui.Dim("-")
	}
	return provenance.Short(r.Revision)
}

func by(r history.Record) string {
	switch {
	case r.User != "" && r.Machine != "":
		return r.User + "@" + r.Machine
	case r.Machine != "":
		return r.Machine
	case r.User != "":
		return r.User
	}
	return ui.Dim("-")
}

// parseSince accepts a Go duration (36h), a day count (7d), or a date.
func parseSince(s string, at time.Time) (time.Time, error) {
	if n, ok := strings.CutSuffix(s, "d"); ok {
		if days, err := strconv.Atoi(n); err == nil && days >= 0 {
			return at.AddDate(0, 0, -days), nil
		}
	}
	if d, err := time.ParseDuration(s); err == nil && d >= 0 {
		return at.Add(-d), nil
	}
	if t, err := time.ParseInLocation("2006-01-02", s, time.Local); err == nil {
		return t, nil
	}
	return time.Time{}, fmt.Errorf("--since wants an age like 36h or 7d, or a date like 2026-10-01; got %q", s)
}

// runRecovery prints the recovery timeline of the deploy with id among the
// joined records. f still applies: the deploy must match it, and --since
// bounds the other deploys the timeline reads.
func runRecovery(ctx *Context, id, operatorPath string, f history.Filter, all []history.Record) error {
	var target *history.Record
	var others []history.Record
	for _, r := range all {
		switch {
		case r.ID == id && r.Project == f.Project && r.Env == f.Env && r.Service == f.Service:
			if f.Match(r) {
				t := r
				target = &t
			}
		case f.Since.IsZero() || !r.Time.Before(f.Since):
			others = append(others, r)
		}
	}
	if target == nil {
		return fmt.Errorf("no deploy %s of %s/%s/%s recorded", id, f.Project, f.Env, f.Service)
	}

	operator := history.Source{Name: history.SourceOperator, State: history.Unavailable, Reason: "no --operator report"}
	var actions []*history.OperatorAction
	if operatorPath != "" {
		a, err := readOperatorReport(operatorPath)
		if err != nil {
			operator.Reason = err.Error()
		} else {
			operator = history.Source{Name: history.SourceOperator, State: history.Available}
			if !a.About(id) {
				operator.Reason = "report is about another deploy"
			}
			actions = append(actions, a)
		}
	}

	t := history.Recovery(*target, others, actions)
	t.Sources = []history.Source{{Name: history.SourceLocal, State: history.Available}, operator}
	if ctx.JSON {
		return ctx.writeJSON(t)
	}

	fmt.Fprintf(ctx.Out, "deploy %s of %s/%s/%s\n", t.DeployID, t.Project, t.Env, t.Service)
	fmt.Fprintf(ctx.Out, "service restoration: %s\n", status(t.Restoration))
	repair := status(t.Repair.Status)
	for _, l := range [][2]string{{"issue", t.Repair.Issue}, {"pr", t.Repair.PR}} {
		if l[1] != "" {
			repair += "; " + l[0] + " " + l[1]
		}
	}
	fmt.Fprintf(ctx.Out, "permanent repair: %s\n", repair)
	for _, s := range t.Sources {
		line := s.Name + ": " + s.State
		if s.Reason != "" {
			line += " (" + s.Reason + ")"
		}
		if s.State == history.Unavailable {
			line = ui.Yellow(line)
		}
		fmt.Fprintln(ctx.Out, line)
	}
	fmt.Fprintln(ctx.Out)
	tbl := ui.NewTable("WHEN", "SOURCE", "EVENT", "OUTCOME", "EVIDENCE")
	for _, e := range t.Events {
		when := ui.Dim("-")
		if !e.Time.IsZero() {
			when = e.Time.Local().Format("2006-01-02 15:04:05")
		}
		tbl.Row(when, e.Source, e.Event, e.Outcome, e.Ref)
	}
	tbl.Render(ctx.Out)
	return nil
}

func status(s history.Status) string {
	out := strings.ReplaceAll(s.State, "_", " ")
	if s.At != nil {
		out += " at " + s.At.Local().Format("2006-01-02 15:04:05")
	}
	if s.Ref != "" {
		out += " (" + s.Ref + ")"
	}
	return out
}

// readOperatorReport reads a saved Operator execution report for one action.
func readOperatorReport(path string) (*history.OperatorAction, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var rep history.OperatorReport
	if err := json.Unmarshal(data, &rep); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if rep.Version != 1 || rep.Action == nil {
		return nil, fmt.Errorf("%s is not a version 1 report for one action", path)
	}
	return rep.Action, nil
}

func popStringFlag(args *[]string, name string) string {
	out := (*args)[:0]
	val := ""
	for i := 0; i < len(*args); i++ {
		a := (*args)[i]
		if a == name && i+1 < len(*args) {
			val = (*args)[i+1]
			i++
			continue
		}
		if strings.HasPrefix(a, name+"=") {
			val = strings.TrimPrefix(a, name+"=")
			continue
		}
		out = append(out, a)
	}
	*args = out
	return val
}
