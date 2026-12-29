package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/connect"
	"github.com/madelinecameron/houseparty/internal/deploy"
	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/leadtime"
	"github.com/madelinecameron/houseparty/internal/provenance"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/shellquote"
	"github.com/madelinecameron/houseparty/internal/ui"
)

const deployTargetUsage = "<project> <env> (<service> | --all)"

var cmdDeploy = &Command{
	Name:  "deploy",
	Args:  deployTargetUsage + " [--force] [--watch[=<dur>]]",
	Short: "Deploy a service (or every deployable service in an env)",
	Long: `Run the deploy method declared on a service: docker compose (over ssh on the
target box), a Render deploy, a custom script, or files (a git archive of
origin/<branch> unpacked on the box). Use exact project, environment,
and service names. Use --all to deploy every service in the environment
that declares a deploy config.

Always preview first:

  houseparty deploy acme prod web --dry-run
  houseparty deploy acme prod --all --dry-run
  houseparty deploy acme prod web

Deploy and rollback take a per-service lock on the box (flock), and each
deploy leaves a marker there naming its deploy id. A deploy with rollback
requires flock and verifies its rollback baseline under the lock.

--watch keeps probing the health check after the deploy, every 15s for 15
minutes (--watch=5m sets the window; a bare word after --watch stays a
positional argument). 3 unhealthy answers in a row fail the watch. A service
with deploy.rollback: true is then rolled back, unless the box no longer runs
what this deploy shipped; any other service is reported, not reverted. A
probe that fails while the box is unreachable over ssh does not count. With
--watch, deploy.retire and the removal of old images wait until the watch
passes.

After a healthy compose deploy, the old images of the repositories of the
compose project's containers are removed from the box, tagged ones and
untagged ones with the same source label, entrypoint and command as a
container's image. Each one a container uses stays, and so do the newest 3
others. A failure there is only a warning.

  houseparty deploy acme prod web --watch

With --watch, --work-ref <ref> (repeatable) links work to the deploy and
--pr-url <url> names the deployed pull request.

A service with a restart: block is drained first: told a restart is coming,
then waited for until it is ready or restart.wait ends. If work still runs
then, the deploy is deferred (exit 7) unless --force is given.

Exit codes with --watch:
  0  watch passed
  1  deploy failed
  3  watch failed and the service was rolled back; the old revision is healthy
  4  rollback failed, or the old revision is unhealthy too
  5  inconclusive: unreachable, superseded by a newer deploy, or stopped
  6  watch failed, no revert (deploy.rollback is off, or render/script)
  7  deferred: the service still had work running (with or without --watch)`,
	Run: runDeploy,
}

func runDeploy(ctx *Context, args []string) error {
	wo, err := parseWatchFlags(&args)
	if err != nil {
		return err
	}
	wantArgs := 3
	if wo.all {
		wantArgs = 2
	}
	if err := actionArgs(args, "houseparty deploy "+deployTargetUsage, wantArgs, wantArgs); err != nil {
		return err
	}
	reg, err := ctx.actionRegistry()
	if err != nil {
		return err
	}
	service := ""
	if !wo.all {
		service = args[2]
	}
	env, targets, err := reg.DeployTargets(args[0], args[1], service, wo.all)
	if err != nil {
		return err
	}
	if wo.enabled {
		for _, svc := range targets {
			if !hasHealth(svc) {
				return fmt.Errorf("--watch needs a health check, and %s declares none", svc.Name)
			}
		}
	}

	plans := make([]*deploy.Plan, len(targets))
	for i, svc := range targets {
		plan, err := deploy.Build(svc)
		if err != nil {
			return fmt.Errorf("deploy %s/%s: %w", env.Key(), svc.Name, err)
		}
		plans[i] = plan
	}

	out := ctx.Err
	if ctx.DryRun {
		out = ctx.Out
	}
	fmt.Fprintf(out, "# Deploy targets (%d)\n", len(targets))
	for _, svc := range targets {
		fmt.Fprintf(out, "# %s/%s (%s)\n", env.Key(), svc.Name, svc.Deploy.Method)
	}

	// Prepare every target's inputs before connecting to the first box.
	stdins := make([][]byte, len(targets))
	for i, plan := range plans {
		if ctx.DryRun || !plan.HasStdin() {
			continue
		}
		svc := targets[i]
		if a := plan.Archive; a != nil {
			if err := a.Fetch(runGit); err != nil {
				return fmt.Errorf("deploy %s: nothing was changed on %s: %w", svc.Name, svc.Host, err)
			}
		}
		stdins[i], err = plan.RenderStdin(ctx.Resolver, os.ReadFile)
		if err != nil {
			return fmt.Errorf("deploy %s: nothing was changed on %s: %w", svc.Name, svc.Host, err)
		}
	}

	var runs []*watched
	var deferred error
	for i, svc := range targets {
		start := now(ctx)
		lock := newBoxLock(env, svc, deployID(env, svc, start))
		if plans[i].Remote != nil {
			lock.drain = newDrainStep(env, svc, !wo.force)
		}
		if a := plans[i].Archive; a != nil {
			lock.revision = a.Rev
		}
		rollback := svc.Deploy.Rollback && !ctx.DryRun
		previous, rollbackBlock := "", ""
		var before map[string]string
		var err error
		if rollback {
			lock.requireLock = true
			previous, before, err = ctx.rollbackBaseline(svc, plans[i], lock)
			if err != nil {
				err = fmt.Errorf("read rollback baseline: %w", err)
			}
			rollbackBlock = migrationRollbackBlock(svc.Deploy, plans[i].Archive, previous, runGit)
		}
		prepared := err == nil
		if prepared {
			err = deployOne(ctx, svc, plans[i], stdins[i], lock)
		}
		if errors.Is(err, errDrainDeferred) {
			deferred = &ExitError{Code: ExitDeferred, Err: fmt.Errorf("deploy %s deferred: it still had work running after %s, so nothing was changed; deploy again later, or pass --force",
				svc.Name, svc.Restart.WaitOrDefault())}
			break
		}
		rolledBackTo, rolledBack := "", false
		remoteAttempt := prepared && plans[i].Remote != nil
		switch {
		case remoteAttempt && hasBoxExit(err, exitBaselineChanged):
			err = fmt.Errorf("rollback baseline changed or could not be verified under the deploy lock; retry the deploy: %w", err)
		case remoteAttempt && hasBoxExit(err, exitLockTimeout):
			err = fmt.Errorf("another operation holds the deploy lock: %w", err)
		case remoteAttempt && hasBoxExit(err, exitLockUnavailable):
			err = fmt.Errorf("could not establish the deploy lock or marker: %w", err)
		case rollback && prepared:
			previous = ctx.withReplaced(svc, previous, before)
			rolledBackTo, rolledBack, err = ctx.checkOrRollBack(svc, previous, rollbackBlock, err, lock)
		}
		if ctx.DryRun {
			if err != nil {
				return fmt.Errorf("deploy %s: %w", svc.Name, err)
			}
			if wo.enabled {
				ctx.printWatchPlan(svc, wo)
			}
			if err := ctx.retire(svc, nil); err != nil {
				return err
			}
			if cleansImages(svc, wo.enabled) {
				ctx.printImageCleanupPlan(svc)
			}
			continue
		}
		opts := recordOpts{
			ID: lock.deployID, WorkRefs: wo.workRefs, PRURL: wo.prURL,
		}
		if wo.enabled && err == nil {
			opts.Watch = &history.Watch{State: history.WatchWatching, Until: now(ctx).Add(wo.window + watchGrace).UTC()}
		}
		rec, _ := recordDeploy(ctx, env, svc, plans[i], start, err, rolledBackTo, rolledBack, opts)
		if err != nil {
			if wo.enabled {
				ctx.relayDeployFailure(rec, runs)
			}
			return fmt.Errorf("deploy %s: %w", svc.Name, err)
		}
		if wo.enabled {
			runs = append(runs, &watched{svc: svc, rec: rec, lock: lock, previous: previous, rollbackBlock: rollbackBlock})
			continue
		}
		if err := ctx.retire(svc, lock); err != nil {
			return fmt.Errorf("deploy %s: deployed, but could not delete its retired paths: %w", svc.Name, err)
		}
		if cleansImages(svc, false) {
			ctx.cleanImages(svc)
		}
	}
	if wo.enabled && !ctx.DryRun && len(runs) > 0 {
		if err := ctx.watchAll(runs, wo); err != nil {
			return err
		}
	}
	return deferred
}

// deployID is the id recordDeploy gives the deploy of svc that starts at
// start. It is known before the deploy, so the box marker can carry it.
func deployID(env *registry.Env, svc *registry.Service, start time.Time) string {
	return history.NewID(history.Record{Time: start.UTC(), Machine: machineName(),
		Project: env.Project, Env: env.Env, Service: svc.Name})
}

func machineName() string {
	name, _ := os.Hostname()
	for _, suffix := range []string{".local", ".lan", ".home"} {
		name = strings.TrimSuffix(name, suffix)
	}
	return name
}

// Earlier services never enter the watch loop if a later deploy fails.
func (ctx *Context) relayDeployFailure(rec history.Record, earlier []*watched) {
	for _, w := range earlier {
		reason := "not watched: the deploy of " + rec.Service + " failed"
		ctx.recordWatch(w.rec, history.ResultInconclusive, reason, "", 0, now(ctx).UTC())
	}
}

// retire deletes the service's deploy.retire paths on its box. It runs only
// after a deploy that succeeded and, with rollback, passed its health check,
// so a rolled-back service still finds what the old revision reads.
func (ctx *Context) retire(svc *registry.Service, lock *boxLock) error {
	cmd := deploy.RetireCommand(svc)
	if cmd == nil {
		return nil
	}
	paths := strings.Join(svc.Deploy.Retire, " ")
	if ctx.DryRun {
		fmt.Fprintf(ctx.Out, "%s then deletes on %s: %s\n", ui.Dim("#"), svc.Host, paths)
		return nil
	}
	fmt.Fprintln(ctx.Err, ui.Info(fmt.Sprintf("deleting retired paths on %s: %s", svc.Host, paths)))
	if lock != nil && (lock.requireLock || lock.drain != nil) {
		cmd = lockedShell(cmd, lock.forAttempt())
	}
	_, err := ctx.onBox(svc, cmd)
	return err
}

// recordOpts are what a deploy run with --watch adds to its record.
type recordOpts struct {
	ID       string         // the deploy id; "" derives it
	Watch    *history.Watch // set when the deploy is watched
	WorkRefs []string
	PRURL    string
}

// recordDeploy logs the outcome locally and reports optional metrics.
func recordDeploy(ctx *Context, env *registry.Env, svc *registry.Service, plan *deploy.Plan, start time.Time, deployErr error, rolledBackTo string, rolledBack bool, opts recordOpts) (history.Record, *leadtime.Report) {
	r := history.Record{
		Watch:        opts.Watch,
		WorkRefs:     opts.WorkRefs,
		PRURL:        opts.PRURL,
		RolledBackTo: rolledBackTo,
		RolledBack:   rolledBack,
		Time:         start.UTC(),
		Project:      env.Project,
		Env:          env.Env,
		Service:      svc.Name,
		Method:       svc.Deploy.Method,
		Host:         svc.Host,
		OK:           deployErr == nil,
		Duration:     now(ctx).Sub(start),
		User:         os.Getenv("USER"),
		Version:      Version,
		HealthCheck:  hasHealth(svc),
	}
	if deployErr != nil {
		r.Error = deployErr.Error()
	}
	if rolledBack {
		at := now(ctx).UTC()
		r.RolledBackAt = &at
	}
	r.Machine = machineName()
	if svc.Source != nil {
		r.Repo = svc.Source.Repo
		r.Branch = provenance.Branch(svc.Source)
	}
	if deployErr == nil {
		rev, err := ctx.deployedRevision(svc)
		if err != nil {
			fmt.Fprintln(ctx.Err, ui.Warn("could not read the deployed revision: "+err.Error()))
		}
		if rev == "" {
			rev = shippedRevision(svc, plan, runGit)
		}
		r.Revision = rev
	}
	r.ID = opts.ID
	if r.ID == "" {
		r.ID = history.NewID(r)
	}
	if r.Revision != "" {
		r.PreviousRevision = ctx.previousRevision(r)
	}
	lt := ctx.measureLeadTime(r)
	if lt != nil {
		r.Commits = lt.Commits
	}
	if r.PRURL == "" {
		r.PRURL = prURL(r, lt)
	}
	if len(r.WorkRefs) > 0 {
		r.WorkRef = r.WorkRefs[0]
	} else if r.PRURL != "" {
		r.WorkRef = r.PRURL
		r.WorkRefs = []string{r.PRURL}
	}
	if err := history.Append(history.Path(config.ConfigDir()), r); err != nil {
		fmt.Fprintln(ctx.Err, ui.Warn("could not record deploy in history: "+err.Error()))
	}
	if ctx.PushMetrics != nil {
		if err := ctx.PushMetrics(r, lt); err != nil {
			fmt.Fprintln(ctx.Err, ui.Warn("could not push deploy metrics: "+err.Error()))
		}
	}
	return r, lt
}

func prURL(r history.Record, lt *leadtime.Report) string {
	if lt == nil || len(lt.PRs) != 1 {
		return ""
	}
	repo, ok := leadtime.GitHubRepo(r.Repo)
	if !ok {
		return ""
	}
	return fmt.Sprintf("https://github.com/%s/pull/%d", repo, lt.PRs[0])
}

// measureLeadTime runs LeadTime for a successful deploy whose revision and
// source repo are known, against r.PreviousRevision. It warns and returns nil when that fails.
func (ctx *Context) measureLeadTime(r history.Record) *leadtime.Report {
	if ctx.LeadTime == nil || !r.OK || r.Revision == "" || r.Repo == "" {
		return nil
	}
	lt, err := ctx.LeadTime(r, r.PreviousRevision)
	if err != nil {
		fmt.Fprintln(ctx.Err, ui.Warn("could not measure merge-to-deploy: "+err.Error()))
		return nil
	}
	return lt
}

func (ctx *Context) previousRevision(r history.Record) string {
	all, _, _ := history.Read(history.Path(config.ConfigDir()))
	prev := history.Record{}
	for _, p := range history.Join(all, now(ctx)) {
		reverted := p.RolledBack || (p.Watch != nil && p.Watch.RolledBackTo != "")
		if p.OK && !reverted && p.Revision != "" && p.ID != r.ID && p.Time.Before(r.Time) &&
			p.Project == r.Project && p.Env == r.Env && p.Service == r.Service && p.Time.After(prev.Time) {
			prev = p
		}
	}
	return prev.Revision
}

// githubLeadTime measures a deploy on GitHub through gh. A source that is
// not on GitHub measures nothing.
func githubLeadTime(r history.Record, previous string) (*leadtime.Report, error) {
	repo, ok := leadtime.GitHubRepo(r.Repo)
	if !ok {
		return nil, nil
	}
	return leadtime.Measure(context.Background(), leadtime.GH, repo, r.Branch, previous, r.Revision, r.Time.Add(r.Duration))
}

// deployedRevision reads back the commit a service now runs. A service that
// declares no way to read one returns an empty revision and no error.
func (ctx *Context) deployedRevision(svc *registry.Service) (string, error) {
	read, err := provenance.PlanRead(svc)
	if err != nil || read == nil {
		return "", err
	}
	return ctx.readDeployed(svc, read)
}

// shippedRevision is the commit a deploy shipped, for when the box cannot be
// asked: the archive a files deploy sent, or, for a service with no source
// repository, the commit of the registry holding its deploy files when those
// files are committed as they are.
func shippedRevision(svc *registry.Service, plan *deploy.Plan, git deploy.Git) string {
	if plan == nil {
		return ""
	}
	if a := plan.Archive; a != nil {
		return a.Rev
	}
	if (svc.Source != nil && svc.Source.Repo != "") || len(plan.Files) == 0 {
		return ""
	}
	args := []string{"status", "--porcelain", "--"}
	for _, f := range plan.Files {
		abs, err := filepath.Abs(f.Local)
		if err != nil {
			return ""
		}
		args = append(args, abs)
	}
	dir := filepath.Dir(args[3])
	if out, err := git(dir, args...); err != nil || len(bytes.TrimSpace(out)) > 0 {
		return ""
	}
	out, err := git(dir, "rev-parse", "--verify", "HEAD^{commit}")
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// deployOne runs a plan. stdin, when the plan reads one, carries app.env, the
// deploy files and the registry password, and is the only way they reach the
// box. A plan that runs on a box runs holding lock there.
func deployOne(ctx *Context, svc *registry.Service, plan *deploy.Plan, stdin []byte, lock *boxLock) error {
	// A compose deploy runs on the target box: wrap the command in ssh.
	var argv []string
	if plan.Remote != nil {
		command := remoteShell(plan)
		if lock != nil && !ctx.DryRun {
			command = lockedShell(command, lock)
		}
		cp, err := connect.Build(plan.Remote, connect.Options{
			DefaultUser: ctx.Cfg.DefaultSSHUser,
			Tailnet:     ctx.Cfg.Tailnet,
			Command:     command,
		})
		if err != nil {
			return err
		}
		argv = cp.Argv
	} else {
		argv = plan.Argv
	}

	if ctx.DryRun {
		if plan.Dir != "" && plan.Remote == nil {
			fmt.Fprintf(ctx.Out, "%s cd %s\n", ui.Dim("#"), plan.Dir)
		}
		if plan.HasAppEnv() {
			fmt.Fprintf(ctx.Out, "%s writes %s (0600) via stdin: %s (values redacted)\n",
				ui.Dim("#"), plan.AppEnvPath(), strings.Join(plan.AppEnvKeys(), ", "))
		}
		for _, name := range plan.EnvFileNames() {
			fmt.Fprintf(ctx.Out, "%s writes %s (0600) via stdin: %s (values redacted)\n",
				ui.Dim("#"), plan.EnvFilePath(name), strings.Join(plan.EnvFiles[name], ", "))
		}
		for _, f := range plan.Files {
			size := "unreadable"
			if fi, err := os.Stat(f.Local); err == nil {
				size = fmt.Sprintf("%d bytes", fi.Size())
			}
			fmt.Fprintf(ctx.Out, "%s writes %s (%04o, %s) via stdin from %s\n",
				ui.Dim("#"), plan.DestPath(f), f.Mode, size, f.Local)
		}
		if a := plan.Archive; a != nil {
			paths := "the whole tree"
			if len(a.Paths) > 0 {
				paths = strings.Join(a.Paths, " ")
			}
			fmt.Fprintf(ctx.Out, "%s fetches %s in %s and sends git archive of %s via stdin\n",
				ui.Dim("#"), a.Shipping(), a.Checkout, paths)
		}
		if l := plan.Login; l != nil {
			fmt.Fprintf(ctx.Out, "%s docker login %s -u %s, password via stdin (redacted)\n",
				ui.Dim("#"), l.Host, l.Username)
		}
		if d := lock.drainStep(); d != nil {
			then := "defers the deploy"
			if !d.deferOnTimeout {
				then = "deploys anyway"
			}
			fmt.Fprintf(ctx.Out, "%s first drains %s on the box and waits up to %s for it to finish its work; then %s if it has not\n",
				ui.Dim("#"), svc.Name, d.restart.WaitOrDefault(), then)
		}
		if svc.Deploy.Rollback {
			target, blocked := rollbackPlan(svc.Deploy)
			failure := "rolls back " + target
			if blocked != "" {
				failure = "reports failure without rollback (" + blocked + ")"
			}
			fmt.Fprintf(ctx.Out, "%s then checks health for up to %s; if it stays unhealthy, %s\n", ui.Dim("#"), ctx.healthWithin(), failure)
		}
		fmt.Fprintln(ctx.Out, quoteArgv(argv))
		return nil
	}

	fmt.Fprintf(ctx.Err, "%s\n", ui.Info(plan.Note))
	if a := plan.Archive; a != nil {
		fmt.Fprintf(ctx.Err, "%s\n", ui.Info(fmt.Sprintf("shipping %s (%s, %d bytes)", a.Ref(), a.Rev[:min(12, len(a.Rev))], len(a.Tar))))
	}
	if plan.HasAppEnv() {
		fmt.Fprintf(ctx.Err, "%s\n", ui.Info(fmt.Sprintf("writing %s: %s", plan.AppEnvPath(), strings.Join(plan.AppEnvKeys(), ", "))))
	}
	for _, name := range plan.EnvFileNames() {
		fmt.Fprintf(ctx.Err, "%s\n", ui.Info(fmt.Sprintf("writing %s: %s", plan.EnvFilePath(name), strings.Join(plan.EnvFiles[name], ", "))))
	}
	for _, f := range plan.Files {
		fmt.Fprintf(ctx.Err, "%s\n", ui.Info("writing "+plan.DestPath(f)))
	}
	if l := plan.Login; l != nil {
		fmt.Fprintf(ctx.Err, "%s\n", ui.Info(fmt.Sprintf("logging in to %s as %s", l.Host, l.Username)))
	}
	c := exec.Command(argv[0], argv[1:]...)
	if plan.Remote == nil {
		c.Dir = plan.Dir
	}
	c.Env = os.Environ()
	for k, v := range plan.Env {
		c.Env = append(c.Env, k+"="+v)
	}
	c.Stdin, c.Stdout, c.Stderr = os.Stdin, ctx.Out, ctx.Err
	// Only a drained deploy reads its stderr: a separate writer would copy
	// stdout and stderr in two goroutines even when they share one writer.
	var log *drainLog
	if lock.drainStep() != nil {
		log = &drainLog{w: ctx.Err}
		c.Stderr = log
	}
	if stdin != nil {
		c.Stdin = bytes.NewReader(stdin)
	}
	err := c.Run()
	ctx.recordDrain(lock.drainStep(), log)
	if drainDeferred(err, lock.drainStep(), log) {
		return errDrainDeferred
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(ctx.Err, ui.OK("deployed "+svc.Name))
	return nil
}

// remoteShell builds the command to run on the box for a compose deploy,
// including the cd into the app directory. A failed cd exits: the script is a
// sequence of `;`-separated steps, so `cd && script` would run every step
// after the first in the login directory.
func remoteShell(plan *deploy.Plan) []string {
	// plan.Argv is ["sh","-c","docker compose ..."]; prepend the cd.
	inner := plan.Argv[len(plan.Argv)-1]
	if plan.Dir != "" {
		inner = fmt.Sprintf("cd %s || { echo %s >&2; exit 1; }; %s", plan.Dir,
			shellquote.Quote("deploy aborted: "+plan.Dir+" does not exist on the box (create it, then deploy again)"), inner)
	}
	return []string{"sh", "-c", inner}
}

func quoteArgv(argv []string) string {
	out := ""
	for i, a := range argv {
		if i > 0 {
			out += " "
		}
		if containsSpace(a) {
			out += fmt.Sprintf("%q", a)
		} else {
			out += a
		}
	}
	return out
}

func containsSpace(s string) bool {
	for _, r := range s {
		if r == ' ' || r == '\t' {
			return true
		}
	}
	return false
}

// runGit runs git in dir. A failure carries git's stderr.
func runGit(dir string, args ...string) ([]byte, error) {
	c := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var stderr bytes.Buffer
	c.Stderr = &stderr
	out, err := c.Output()
	if err != nil {
		return nil, fmt.Errorf("%w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return out, nil
}
