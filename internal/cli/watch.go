package cli

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/signal"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/deploy"
	"github.com/madelinecameron/houseparty/internal/health"
	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/provenance"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/ui"
)

var deployPRURL = regexp.MustCompile(`^https://github\.com/[a-zA-Z0-9_.-]+/[a-zA-Z0-9_.-]+/pull/[1-9][0-9]*$`)

// DefaultWatchWindow is how long a bare --watch keeps probing; DefaultWatchEvery
// is the pause between probes.
const (
	DefaultWatchWindow = 15 * time.Minute
	DefaultWatchEvery  = 15 * time.Second
)

// watchFailStreak is how many unhealthy answers in a row fail a watch.
const watchFailStreak = 3

// watchGrace is added to a watch's window in the deploy record's Until, for
// the rollback that may follow the last probe and for the deploys of the
// rest of an env, which run before the window starts.
const watchGrace = 5 * time.Minute

// Exit codes of deploy --watch. A failed deploy exits 1 as before.
const (
	ExitRolledBack     = 3
	ExitRollbackFailed = 4
	ExitInconclusive   = 5
	ExitWatchFailed    = 6
)

// watchOpts are deploy's --watch, --notify and --work-ref.
type watchOpts struct {
	enabled  bool
	window   time.Duration
	all      bool
	notify   []string
	workRefs []string
	prURL    string
	// force restarts a draining service when its wait ends with work still
	// running, instead of deferring the deploy.
	force bool
}

// parseWatchFlags takes deploy's watch flags out of args. --watch alone means
// DefaultWatchWindow; a duration needs --watch=<dur>, so the word after a
// bare --watch stays a positional argument.
func parseWatchFlags(args *[]string) (watchOpts, error) {
	var o watchOpts
	var rest []string
	in := *args
	value := func(i *int, name string) (string, error) {
		a := in[*i]
		if v, ok := strings.CutPrefix(a, name+"="); ok {
			return v, nil
		}
		if *i+1 >= len(in) {
			return "", fmt.Errorf("%s needs a value", name)
		}
		*i++
		return in[*i], nil
	}
	for i := 0; i < len(in); i++ {
		a := in[i]
		switch {
		case a == "--all":
			o.all = true
		case a == "--watch":
			o.enabled, o.window = true, DefaultWatchWindow
		case strings.HasPrefix(a, "--watch="):
			d, err := time.ParseDuration(strings.TrimPrefix(a, "--watch="))
			if err != nil || d <= 0 {
				return o, fmt.Errorf("--watch wants a duration like 15m, got %q", strings.TrimPrefix(a, "--watch="))
			}
			o.enabled, o.window = true, d
		case a == "--force":
			o.force = true
		case a == "--notify" || strings.HasPrefix(a, "--notify="):
			v, err := value(&i, "--notify")
			if err != nil {
				return o, err
			}
			if v = strings.TrimSpace(v); v == "" || strings.HasPrefix(v, "-") || !strings.Contains(v, ":") {
				return o, fmt.Errorf("--notify wants a Mailbox address like agent:<name>, got %q", v)
			}
			o.notify = append(o.notify, v)
		case a == "--work-ref" || strings.HasPrefix(a, "--work-ref="):
			v, err := value(&i, "--work-ref")
			if err != nil {
				return o, err
			}
			if v = strings.TrimSpace(v); v == "" || strings.HasPrefix(v, "-") {
				return o, errors.New("--work-ref needs a work reference")
			}
			if !slices.Contains(o.workRefs, v) {
				o.workRefs = append(o.workRefs, v)
			}
		case a == "--pr-url" || strings.HasPrefix(a, "--pr-url="):
			v, err := value(&i, "--pr-url")
			if err != nil {
				return o, err
			}
			if !deployPRURL.MatchString(v) {
				return o, errors.New("--pr-url needs a canonical GitHub pull request URL")
			}
			o.prURL = v
		case strings.HasPrefix(a, "-"):
			return o, fmt.Errorf("unknown deploy option %q", a)
		default:
			rest = append(rest, a)
		}
	}
	if !o.enabled && (len(o.notify) > 0 || len(o.workRefs) > 0 || o.prURL != "") {
		return o, errors.New("--notify, --work-ref and --pr-url only apply with --watch")
	}
	*args = rest
	return o, nil
}

func (ctx *Context) watchEvery() time.Duration {
	if ctx.WatchEvery > 0 {
		return ctx.WatchEvery
	}
	return DefaultWatchEvery
}

func hasHealth(svc *registry.Service) bool {
	h := svc.Health
	return h != nil && (h.HTTP != "" || h.TCP != "" || h.Cmd != "")
}

// canRevert says whether a watch may roll svc back, and why not.
func canRevert(svc *registry.Service) (bool, string) {
	d := svc.Deploy
	switch {
	case d.Method != "files" && d.Method != "compose":
		return false, "a " + d.Method + " deploy cannot roll back"
	case !d.Rollback:
		return false, "deploy.rollback is off"
	}
	return true, ""
}

// watched is one service under watch.
type watched struct {
	svc      *registry.Service
	rec      history.Record // its deploy record
	lock     *boxLock
	previous string // what ran before the deploy, read when it can roll back

	streak      int
	failures    []string // the last failing probe answers
	unreachable bool     // the last probe found the box unreachable
	healthy     bool     // the last probe completed successfully

	done         bool
	result       string
	reason       string
	rolledBackTo string
}

func (w *watched) end(result, reason string) {
	w.done, w.result, w.reason = true, result, reason
}

// printWatchPlan is what --dry-run --watch shows for one service.
func (ctx *Context) printWatchPlan(svc *registry.Service, o watchOpts) {
	then := "roll it back to what runs now"
	if ok, why := canRevert(svc); !ok {
		then = "report it failed, with no revert (" + why + ")"
	}
	fmt.Fprintf(ctx.Out, "%s then watches %s health every %s for %s; %d failed probes in a row %s\n",
		ui.Dim("#"), svc.Name, ctx.watchEvery(), o.window, watchFailStreak, then)
}

// watchAll probes every service of runs until the window ends, one window
// for all of them, then records, reports and relays each result. A failing
// service is handled on its own; the rest keep being watched.
func (ctx *Context) watchAll(runs []*watched, o watchOpts) error {
	sig, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	started := time.Now()
	deadline := started.Add(o.window)
	every := ctx.watchEvery()
	fmt.Fprintln(ctx.Err, ui.Info(fmt.Sprintf("watching %s for %s: a probe every %s, %d unhealthy answers in a row fail it",
		watchedNames(runs), o.window, every, watchFailStreak)))

loop:
	for pending(runs) > 0 {
		left := time.Until(deadline)
		if left <= 0 {
			for _, w := range runs {
				switch {
				case w.done:
				case w.unreachable:
					w.end(history.ResultInconclusive, "the box was unreachable at the end of the window")
				default:
					w.end(history.ResultPassed, "")
				}
			}
			break
		}
		select {
		case <-sig.Done():
			for _, w := range runs {
				if !w.done {
					w.end(history.ResultInconclusive, "the watch was stopped before its window ended")
				}
			}
			break loop
		case <-time.After(min(every, left)):
		}
		for _, w := range runs {
			if !w.done {
				ctx.watchTick(w)
			}
		}
	}

	took := time.Since(started)
	code := 0
	var summary []string
	for _, w := range runs {
		ctx.finishWatch(w, o, took)
		c := watchExitCode(w.result)
		code = worseExit(code, c)
		line := w.svc.Name + ": " + w.result
		if w.reason != "" {
			line += " (" + w.reason + ")"
		}
		summary = append(summary, line)
	}
	if code == 0 {
		fmt.Fprintln(ctx.Err, ui.OK("watch passed: "+watchedNames(runs)))
		return nil
	}
	return &ExitError{Code: code, Err: errors.New("watch: " + strings.Join(summary, "; "))}
}

func pending(runs []*watched) int {
	n := 0
	for _, w := range runs {
		if !w.done {
			n++
		}
	}
	return n
}

func watchedNames(runs []*watched) string {
	names := make([]string, len(runs))
	for i, w := range runs {
		names[i] = w.svc.Name
	}
	return strings.Join(names, ", ")
}

// watchTick probes one service once.
func (ctx *Context) watchTick(w *watched) {
	if id := ctx.readMarker(w.svc, w.lock); id != "" && id != w.lock.deployID {
		fmt.Fprintln(ctx.Err, ui.Warn(fmt.Sprintf("%s was deployed again (deploy %s); this watch stands down", w.svc.Name, id)))
		w.end(history.ResultInconclusive, "superseded by "+id)
		return
	}
	err := ctx.watchProbe(w.svc)
	w.healthy = err == nil
	if err == nil {
		w.streak, w.unreachable = 0, false
		return
	}
	if w.svc.Shellable() && !ctx.boxReachable(w.svc) {
		w.unreachable = true
		fmt.Fprintln(ctx.Err, ui.Warn(fmt.Sprintf("%s: probe failed and %s is unreachable; not counted: %v", w.svc.Name, w.svc.Host, err)))
		return
	}
	w.unreachable = false
	w.streak++
	w.failures = append(w.failures, err.Error())
	if len(w.failures) > watchFailStreak {
		w.failures = w.failures[len(w.failures)-watchFailStreak:]
	}
	fmt.Fprintln(ctx.Err, ui.Warn(fmt.Sprintf("%s unhealthy (%d/%d): %v", w.svc.Name, w.streak, watchFailStreak, err)))
	if w.streak >= watchFailStreak {
		ctx.watchFailed(w)
	}
}

func (ctx *Context) watchProbe(svc *registry.Service) error {
	if ctx.WatchProbe != nil {
		return ctx.WatchProbe(svc)
	}
	return health.Once(context.Background(), svc.Health, ctx.healthRunner(svc))
}

func (ctx *Context) boxReachable(svc *registry.Service) bool {
	if ctx.BoxReachable != nil {
		return ctx.BoxReachable(svc)
	}
	_, err := ctx.onBox(svc, []string{"true"})
	return err == nil
}

// watchFailed handles a service that failed its watch: report it, or, when
// it opts in to rollback and still runs what this deploy shipped, revert it.
func (ctx *Context) watchFailed(w *watched) {
	svc := w.svc
	reason := fmt.Sprintf("%d failed probes: %s", w.streak, w.failures[len(w.failures)-1])
	if ok, why := canRevert(svc); !ok {
		w.end(history.ResultFailed, reason+"; no revert: "+why)
		return
	}
	if w.rec.Revision != "" {
		if cur, err := ctx.deployedRevision(svc); err == nil && cur != "" && !sameRevision(cur, w.rec.Revision) {
			w.end(history.ResultInconclusive, "superseded: the box runs "+provenance.Short(cur)+", not "+provenance.Short(w.rec.Revision))
			return
		}
	}
	if w.previous == "" {
		w.end(history.ResultFailed, reason+"; nothing to roll back to")
		return
	}
	short := deploy.DescribePrevious(w.previous)
	fmt.Fprintln(ctx.Err, ui.Warn(fmt.Sprintf("%s failed its watch; rolling back to %s", svc.Name, short)))
	failedRollback := func(detail string) {
		observed := ctx.readPrevious(svc)
		if observed == "" {
			observed = "unknown"
		}
		w.end(history.ResultRollbackFailed, fmt.Sprintf("rollback target=%s observed=%s; %s; %s", w.previous, observed, reason, detail))
	}
	if err := ctx.rollBack(svc, w.previous, w.lock.forRollback()); err != nil {
		if isSuperseded(err) {
			w.end(history.ResultInconclusive, "superseded: another deploy took the box before the rollback")
			return
		}
		failedRollback(fmt.Sprintf("rollback to %s failed: %v", short, err))
		return
	}
	w.rolledBackTo = w.previous
	if err := ctx.waitHealthy(svc); err != nil {
		failedRollback(fmt.Sprintf("rolled back to %s, which is unhealthy too: %v", short, err))
		return
	}
	fmt.Fprintln(ctx.Err, ui.OK(fmt.Sprintf("rolled back %s to %s; it is healthy", svc.Name, short)))
	w.end(history.ResultRolledBack, reason+"; rolled back to "+short)
}

// finishWatch records a watch's result and relays it. A passed watch then
// deletes the service's retired paths, removes a compose service's old
// images and sends SHIPPED, which a deploy with --watch holds back until now.
func (ctx *Context) finishWatch(w *watched, o watchOpts, took time.Duration) {
	guarded := w.lock != nil && w.lock.restartUnit != ""
	if guarded && w.result == history.ResultPassed {
		if !w.healthy {
			w.end(history.ResultInconclusive, "no successful final probe for the guarded deploy")
		} else if _, err := ctx.onBox(w.svc, w.lock.completeWatch(deploy.RetireCommand(w.svc))); err != nil {
			w.end(history.ResultInconclusive, "could not finalize the guarded deploy marker: "+err.Error())
		}
	}
	finished := now(ctx).UTC()
	ctx.recordWatch(w.rec, w.result, w.reason, w.rolledBackTo, took, finished)
	var excerpt []string
	if w.result != history.ResultPassed {
		excerpt = w.failures
	}
	ctx.notify(o.notify, newDeployResult(w.rec, w.result, w.reason, w.rolledBackTo, excerpt))
	if guarded && w.lock.recovery != nil && w.result == history.ResultRollbackFailed {
		ctx.writeRollbackEvidence(w.svc, w.lock, finished)
	}
	if w.result != history.ResultPassed {
		return
	}
	if !guarded {
		if err := ctx.retire(w.svc); err != nil {
			fmt.Fprintln(ctx.Err, ui.Warn(fmt.Sprintf("%s passed its watch, but its retired paths could not be deleted: %v", w.svc.Name, err)))
		}
	}
	if cleansImages(w.svc, true) {
		ctx.cleanImages(w.svc)
	}
	announceShipped(ctx, w.svc, w.rec)
}

// recordWatch appends the watch result and publishes the joined deploy and metric.
func (ctx *Context) recordWatch(dep history.Record, result, reason, rolledBackTo string, took time.Duration, finished time.Time) {
	r := history.Record{
		Kind:         history.KindWatch,
		DeployID:     dep.ID,
		Result:       result,
		Reason:       reason,
		WatchSeconds: took.Round(time.Second).Seconds(),
		RolledBackTo: rolledBackTo,
		RolledBack:   result == history.ResultRolledBack,
		Time:         finished,
		Project:      dep.Project,
		Env:          dep.Env,
		Service:      dep.Service,
		Method:       dep.Method,
		Host:         dep.Host,
		User:         dep.User,
		Machine:      dep.Machine,
		Version:      dep.Version,
		Repo:         dep.Repo,
		Branch:       dep.Branch,
		Revision:     dep.Revision,
	}
	r.ID = history.NewID(r)
	if err := history.Append(history.Path(config.ConfigDir()), r); err != nil {
		fmt.Fprintln(ctx.Err, ui.Warn("could not record the watch in history: "+err.Error()))
	}
	ctx.publishDeploy(history.JoinWatch(dep, r))
	if ctx.PushWatch != nil {
		if err := ctx.PushWatch(r); err != nil {
			fmt.Fprintln(ctx.Err, ui.Warn("could not push watch metrics: "+err.Error()))
		}
	}
}

func watchExitCode(result string) int {
	switch result {
	case history.ResultPassed:
		return 0
	case history.ResultRolledBack:
		return ExitRolledBack
	case history.ResultRollbackFailed:
		return ExitRollbackFailed
	case history.ResultFailed:
		return ExitWatchFailed
	}
	return ExitInconclusive
}

// worseExit picks the exit code that needs the most attention: a failed
// rollback, then a rollback, then a failure left in place, then not knowing.
func worseExit(a, b int) int {
	rank := map[int]int{0: 0, ExitInconclusive: 1, ExitWatchFailed: 2, ExitRolledBack: 3, ExitRollbackFailed: 4}
	if rank[b] > rank[a] {
		return b
	}
	return a
}

// sameRevision allows a short commit to match a long one by prefix.
func sameRevision(a, b string) bool {
	a, b = strings.ToLower(strings.TrimSpace(a)), strings.ToLower(strings.TrimSpace(b))
	if a == b {
		return true
	}
	if len(a) > len(b) {
		a, b = b, a
	}
	return len(a) >= 7 && strings.HasPrefix(b, a)
}
