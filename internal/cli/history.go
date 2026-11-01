package cli

import (
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/provenance"
	"github.com/madelinecameron/houseparty/internal/ui"
)

var cmdHistory = &Command{
	Name:  "history",
	Args:  "[project] [env] [service]",
	Short: "Show past deploys run from this machine, newest first",
	Long: `List the deploys 'houseparty deploy' has run from this machine, across every
project, newest first. Each deploy is appended to ~/.houseparty/deploys.jsonl
when it finishes; dry runs are not recorded. Deploys run from other machines
(another laptop, a registry server's post-receive hook) are in their own logs.

  houseparty history
  houseparty history acme prod
  houseparty history --since 7d --failed
  houseparty history -n 50 --json

Flags:
  -n <count>      show at most this many (default 20, 0 for all)
  --since <age>   only deploys newer than this: 36h, 7d, or a date (2026-10-01)
  --failed        only deploys that failed`,
	Run: runHistory,
}

func runHistory(ctx *Context, args []string) error {
	failed := popFlag(&args, "--failed")
	sinceArg := popStringFlag(&args, "--since")
	limitArg := popStringFlag(&args, "-n")
	if len(args) > 3 {
		return fmt.Errorf("usage: houseparty history [project] [env] [service]")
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
		fmt.Fprintln(ctx.Out, ui.Dim("no deploys recorded ("+path+")"))
		return nil
	}

	t := ui.NewTable("WHEN", "PROJECT", "ENV", "SERVICE", "METHOD", "RESULT", "REVISION", "TOOK", "BY")
	for _, r := range picked {
		result := ui.Green("ok")
		if !r.OK {
			result = ui.Red("failed")
		}
		t.Row(r.Time.Local().Format("2006-01-02 15:04"), r.Project, r.Env, r.Service,
			r.Method, result, revision(r), r.Duration.Round(time.Second).String(), by(r))
	}
	t.Render(ctx.Out)
	return nil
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
