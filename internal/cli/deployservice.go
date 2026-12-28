package cli

import (
	"bytes"
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/deploy"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/shellquote"
)

const deployServiceUsage = "<project> <env> <service> <expected-revision> <action-id> [--undo | --status | --guard [--expect-unit <unit>]] [--on-box]"

var cmdDeployService = &Command{
	Name:  "deploy-service",
	Args:  deployServiceUsage,
	Short: "Deploy a files or compose service from its branch, with a receipt and an undo",
	Long: `Ships what deploy ships for a files service (the tip of
origin/<source.branch>, or source.revision when the service pins one) and runs
its after, when the box's REVISION is still the expected revision. Otherwise
it changes nothing and exits 76. It covers the services restart-service may
act on, with or without a unit. It exits 85 for a files service that declares
secrets or env, deploy.rollback or a restart drain.
For a compose service the expected revision is the commit its image was
built from. It pins the image of the branch tip in the deploy files, writes
them, pulls and recreates deploy.service, and waits for its health check.
app.env stays as it is. It exits 85 unless the service names one compose
service, sets deploy.rollback and declares no deploy.migrate or drain.
When the deploy fails, what it replaced is put back and the receipt says
undone (exit 3), or undone_unhealthy when the replaced compose image fails its
health check too (exit 4).
--undo puts back what the same action replaced, unless a newer deploy
replaced this one (exit 76).
--status reads the action receipt without changing the service.
--guard with --json opens a lock session for up to fifteen minutes. Send
check, apply or status, undo, and release on separate lines. A service with a
unit also needs --expect-unit <unit>.
--on-box runs the box commands here instead of over ssh, and fetches into a
clone in ~/.houseparty/checkouts instead of deploy.checkout. It is refused
unless this host is the service's machine.
--dry-run prints the planned request without connecting to the box.
Repeating an action ID returns its receipt. An unfinished receipt blocks replay.`,
	Run: runDeployService,
}

// deployServicePlan is what one action ships and what it replaces. A replay
// takes the revision and deploy id from the action's receipt.
type deployServicePlan struct {
	lock     *boxLock
	svc      *registry.Service
	action   string
	expected string // the REVISION on the box the deploy replaces
	revision string // the commit it ships
	// last is the receipt's state when the plan was read: "", applied,
	// undone or undone_unhealthy.
	last    string
	compose *composeDeploy
}

// parseDeployServiceFlags returns the operation, the unit a guard expects,
// and whether the box is this host.
func parseDeployServiceFlags(flags []string) (operation, unit string, onBox bool, err error) {
	if i := slices.Index(flags, "--on-box"); i >= 0 {
		onBox, flags = true, slices.Delete(slices.Clone(flags), i, i+1)
	}
	switch {
	case len(flags) == 0:
		return "apply", "", onBox, nil
	case slices.Equal(flags, []string{"--undo"}):
		return "undo", "", onBox, nil
	case slices.Equal(flags, []string{"--status"}):
		return "status", "", onBox, nil
	case slices.Equal(flags, []string{"--guard"}):
		return "guard", "", onBox, nil
	case len(flags) == 3 && flags[0] == "--guard" && flags[1] == "--expect-unit" && flags[2] != "":
		return "guard", flags[2], onBox, nil
	}
	return "", "", false, errors.New("need " + deployServiceUsage)
}

func runDeployService(ctx *Context, args []string) error {
	if len(args) < 5 {
		return errors.New("need " + deployServiceUsage)
	}
	operation, unit, onBox, err := parseDeployServiceFlags(args[5:])
	if err != nil {
		return err
	}
	if operation == "guard" && (!ctx.JSON || ctx.DryRun) {
		return errors.New("--guard requires --json and a live connection to the configured service")
	}
	if args[2] == "" || !operatorActionID.MatchString(args[4]) {
		return errors.New("need an exact service, an expected revision and an Operator action ID")
	}
	reg, m, policy, err := ctx.exactService("deploy-service", args)
	if err != nil {
		return err
	}
	svc := m.Service
	lock := newBoxLock(m.Env, svc, "")
	compose := svc.Deploy != nil && svc.Deploy.Method == "compose"
	if !policy.guardable(reg, m.Env, svc) || (svc.Deploy.Method != "files" && !compose) {
		return &ExitError{Code: exitNotGuarded, Err: fmt.Errorf("%s is not a files or compose service deploy-service may act on", lock.service)}
	}
	plan, err := deploy.Build(svc)
	if err != nil {
		return err
	}
	if compose {
		if why := composeDeployRefusal(svc); why != "" {
			return &ExitError{Code: exitNotGuarded, Err: fmt.Errorf("%s %s, which deploy-service needs for a compose service", lock.service, why)}
		}
	} else if plan.HasAppEnv() || svc.Deploy.Rollback || svc.Restart.Drains() {
		// Secrets are not sent from the box, and the health check and drain
		// that deploy runs are not run here.
		return &ExitError{Code: exitNotGuarded, Err: fmt.Errorf("%s declares app.env, deploy.rollback or a drain, which deploy-service does not run", lock.service)}
	}
	expected, err := parseDeployRevision(svc, args[3])
	if err != nil || expected == "" {
		return fmt.Errorf("%s: the expected revision must be a full commit", lock.service)
	}
	lock.setRestart(policy.target(reg, m.Env, svc))
	if operation == "guard" && unit != lock.restartUnit {
		return fmt.Errorf("%s expected unit differs from the registry", lock.service)
	}
	if onBox {
		if err := ctx.useThisBox(svc); err != nil {
			return err
		}
	}
	r := restartReceipt{State: "planned", ActionID: args[4], Service: lock.service, ExpectedRevision: expected, Unit: lock.restartUnit}
	if ctx.DryRun {
		return ctx.writeDeployServiceReceipt(r)
	}
	start := now(ctx)
	p, err := ctx.planDeployService(m.Env, svc, plan, lock, r.ActionID, expected, operation, onBox, start)
	if err != nil {
		return err
	}
	r.Revision, r.Replaced, r.DeployID = p.revision, p.expected, lock.deployID
	if c := p.compose; c != nil {
		r.Image, r.ReplacedImage = c.image, c.replacedImage
	}
	if operation == "guard" {
		var states []string
		err := ctx.runDeployServiceGuard(p, r, func(state string) { states = append(states, state) })
		ctx.recordDeployService(m.Env, p, start, states)
		return err
	}
	if p.revision == "" { // no receipt: nothing applied, nothing to undo
		if operation == "undo" {
			return notRestorable("%s: action %s deployed nothing to undo", lock.service, r.ActionID)
		}
		r.State = "not_applied"
	} else if r.State, r.AppliedAt, err = ctx.runDeployServiceOp(p, operation); err != nil {
		return err
	}
	ctx.recordDeployService(m.Env, p, start, []string{r.State})
	if err := ctx.writeDeployServiceReceipt(r); err != nil {
		return err
	}
	switch {
	case operation == "apply" && r.State == "undone":
		return &ExitError{Code: ExitRolledBack, Err: errors.New("the deploy did not stay in place; the revision it replaced was put back")}
	case operation == "apply" && r.State == "undone_unhealthy":
		return &ExitError{Code: ExitRollbackFailed, Err: errors.New("the deploy failed its health check; the image it replaced was put back and fails it too")}
	case operation == "undo" && r.State == "undone_unhealthy":
		return &ExitError{Code: ExitRollbackFailed, Err: errors.New("the image the deploy replaced was put back and fails its health check")}
	}
	return nil
}

// parseDeployRevision checks a commit a deploy-service names: one in REVISION
// for a files service, one an image was built from for a compose service.
func parseDeployRevision(svc *registry.Service, revision string) (string, error) {
	if svc.Deploy.Method != "compose" {
		return deploy.ParsePrevious(svc, revision)
	}
	if !fullCommit.MatchString(revision) {
		return "", fmt.Errorf("%q is not a full commit", revision)
	}
	return revision, nil
}

func (ctx *Context) writeDeployServiceReceipt(r restartReceipt) error {
	if ctx.JSON {
		return ctx.writeJSON(r)
	}
	fmt.Fprintf(ctx.Out, "%s %s at %s (%s, replaced %s)\n", r.State, r.Service, r.Revision, r.ActionID, r.ExpectedRevision)
	return nil
}

// receipt is where the box keeps the action's receipt, as a shell word.
func (p *deployServicePlan) receipt() string {
	return fmt.Sprintf(`"%s/deploy-%x.receipt"`, boxStateDir, sha256.Sum256([]byte(p.action)))
}

func (p *deployServicePlan) header() string {
	fields := []string{"v1", p.lock.service, p.expected, p.revision, p.lock.deployID}
	if c := p.compose; c != nil {
		fields = append(fields, c.replacedImage, c.replacedRef, c.image)
	}
	return strings.Join(fields, " ")
}

// planDeployService reads the action's receipt and the box's REVISION. A
// replay takes what the receipt names. A new apply or guard refuses unless
// the box runs expected, then fetches the archives of the branch tip and of
// expected and stages both on the box, beside the archives a files deploy
// keeps. Status and undo of an action with no receipt return a plan with no
// revision.
func (ctx *Context) planDeployService(env *registry.Env, svc *registry.Service, plan *deploy.Plan, lock *boxLock, action, expected, operation string, onBox bool, start time.Time) (*deployServicePlan, error) {
	p := &deployServicePlan{lock: lock, svc: svc, action: action, expected: expected}
	if svc.Deploy.Method == "compose" {
		return p, ctx.planComposeDeploy(env, plan, p, operation, start)
	}
	probe, err := deploy.PreviousCommand(svc)
	if err != nil {
		return nil, err
	}
	out, err := ctx.onBox(svc, []string{"sh", "-c", fmt.Sprintf(`( cat %s ) </dev/null 2>/dev/null; printf '\n--houseparty--\n'; %s </dev/null 2>/dev/null`,
		p.receipt(), shellquote.Join(probe))})
	if err != nil {
		return nil, fmt.Errorf("read the box before a deploy: %w", err)
	}
	receipt, current, ok := strings.Cut(out, "\n--houseparty--\n")
	if !ok {
		return nil, errors.New("read the box before a deploy: incomplete answer")
	}
	if receipt = strings.TrimSpace(receipt); receipt != "" {
		return p, p.readReceipt(receipt)
	}
	if operation == "status" || operation == "undo" {
		return p, nil
	}
	if now, err := deploy.ParsePrevious(svc, current); err != nil || now != expected {
		return nil, &ExitError{Code: exitSuperseded, Err: fmt.Errorf("%s runs %q, not the expected revision %s", lock.service, strings.TrimSpace(current), expected)}
	}
	shipped := plan.Archive
	if onBox {
		if shipped.Checkout, err = boxClone(svc, lock.key); err != nil {
			return nil, err
		}
	}
	replaced := &deploy.Archive{Checkout: shipped.Checkout, Branch: shipped.Branch, Paths: shipped.Paths, Dest: shipped.Dest, Pin: expected}
	for _, a := range []*deploy.Archive{shipped, replaced} {
		if err := a.Fetch(runGit); err != nil {
			return nil, fmt.Errorf("deploy %s: nothing was changed on %s: %w", svc.Name, svc.Host, err)
		}
		if err := ctx.stageArchive(svc, lock.archive(a.Rev), a.Tar); err != nil {
			return nil, fmt.Errorf("deploy %s: nothing was changed on %s: stage the archive of %s: %w", svc.Name, svc.Host, a.Rev, err)
		}
	}
	p.revision = shipped.Rev
	lock.deployID, lock.revision = deployID(env, svc, start), shipped.Rev
	if lock.restartUnit != "" {
		lock.migrations = migrationsMark(svc.Deploy.Migrations, shipped, expected, runGit)
	}
	return p, nil
}

// readReceipt takes the revision and deploy id from the receipt's binding,
// and its state from its last line.
func (p *deployServicePlan) readReceipt(receipt string) error {
	unknown := &ExitError{Code: exitReceiptUnknown, Err: errors.New("deploy receipt is incomplete, mismatched or unknown")}
	lines := strings.Split(receipt, "\n")
	f := strings.Fields(lines[0])
	want := 5
	if p.svc.Deploy.Method == "compose" {
		want = 8
	}
	if len(f) != want || f[0] != "v1" || f[1] != p.lock.service || f[2] != p.expected || !expectedDeployID.MatchString(f[4]) {
		return unknown
	}
	revision, err := parseDeployRevision(p.svc, f[3])
	if err != nil || revision == "" {
		return unknown
	}
	if want == 8 {
		image, err := deploy.ParsePrevious(p.svc, f[5])
		if err != nil || image == "" {
			return unknown
		}
		p.compose = &composeDeploy{replacedImage: image, replacedRef: f[6], image: f[7]}
	}
	p.revision, p.lock.deployID, p.lock.revision = revision, f[4], revision
	if last := strings.Fields(lines[len(lines)-1]); len(lines) > 1 && len(last) == 2 {
		p.last = last[0]
	}
	return nil
}

// stageArchive writes tar to archive, a shell word, on the box.
func (ctx *Context) stageArchive(svc *registry.Service, archive string, tar []byte) error {
	script := fmt.Sprintf(`umask 077; a=%s; mkdir -p "${a%%/*}" && cat >"$a.part" && mv -f "$a.part" "$a"`, archive)
	argv, err := ctx.boxCommand(svc, []string{"sh", "-c", script})
	if err != nil {
		return err
	}
	c := exec.Command(argv[0], argv[1:]...)
	c.Stdin, c.Stderr = bytes.NewReader(tar), ctx.Err
	return c.Run()
}

// boxClone is the clone a deploy on the box fetches into, made on first use
// with source.repo as origin. deploy.checkout is a path on the machine that
// deploys by hand.
func boxClone(svc *registry.Service, key string) (string, error) {
	home, err := os.UserHomeDir()
	if err != nil {
		return "", err
	}
	dir := filepath.Join(home, ".houseparty", "checkouts", key+".git")
	if _, err := os.Stat(dir); err == nil {
		return dir, nil
	}
	if svc.Source == nil || svc.Source.Repo == "" {
		return "", fmt.Errorf("%s declares no source.repo to fetch on the box", svc.Name)
	}
	if _, err := runGit(home, "init", "-q", "--bare", dir); err != nil {
		return "", fmt.Errorf("make the clone %s: %w", dir, err)
	}
	if _, err := runGit(dir, "remote", "add", "origin", svc.Source.Repo); err != nil {
		_ = os.RemoveAll(dir)
		return "", fmt.Errorf("make the clone %s: %w", dir, err)
	}
	return dir, nil
}

// open takes the lock and defines the functions the operations share. The
// receipt's first line binds the action to the service, the revision it
// replaces, the one it ships and the deploy id; then applied, undoing and
// undone follow as they happen.
func (p *deployServicePlan) open() (string, error) {
	if p.compose != nil {
		return p.composeOpen()
	}
	ship, err := deploy.RestoreOnBox(p.svc, p.revision, "", p.lock.archive(p.revision))
	if err != nil {
		return "", err
	}
	back, err := deploy.RestoreOnBox(p.svc, p.expected, "", p.lock.archive(p.expected))
	if err != nil {
		return "", err
	}
	return p.lock.acquire("-n", true) + p.receiptShell() + fmt.Sprintf(`
	hp_deploy() { sh -c %[2]s </dev/null >&2 9>&-; }
	hp_undo() {
		printf 'undoing\n' >>"$receipt" && sync -f "$receipt" || exit %[1]d
		%[4]s
		sh -c %[3]s </dev/null >&2 9>&- || exit %[1]d
		hp_mark undone
	}
	`, exitReceiptUnknown, shellquote.Quote(ship), shellquote.Quote(back), p.removeAdded()), nil
}

// receiptShell names the receipt and its binding, and defines hp_last, which
// reads the receipt's last state, and hp_mark, which appends one.
func (p *deployServicePlan) receiptShell() string {
	return fmt.Sprintf(`receipt=%[1]s; expected=%[2]s
	hp_last() {
		last=
		[ -e "$receipt" ] || [ -L "$receipt" ] || return 0
		[ -f "$receipt" ] && [ ! -L "$receipt" ] || exit %[3]d
		IFS= read -r binding <"$receipt" && [ "$binding" = "$expected" ] || exit %[3]d
		last=$(sed -n '2,$p' "$receipt" | tail -n 1)
		case "$last" in applied\ *|undone\ *|undone_unhealthy\ *) ;; *) exit %[3]d;; esac
	}
	hp_mark() {
		at=$(date -u '+%%Y-%%m-%%dT%%H:%%M:%%S.%%NZ') && printf '%%s %%s\n' "$1" "$at" >>"$receipt" && sync -f "$receipt" || exit %[3]d
		last="$1 $at"
	}`, p.receipt(), shellquote.Quote(p.header()), exitReceiptUnknown)
}

// removeAdded deletes, in the deploy path, the files and empty directories
// the shipped archive has and the replaced one lacks, so an undo leaves the
// tree the replaced revision shipped.
func (p *deployServicePlan) removeAdded() string {
	as := ""
	if d := p.svc.Deploy; d.RunAs != "" {
		as = "sudo -n -u " + shellquote.Quote(d.RunAs) + " -H "
	}
	remove := `cd "$1" && while IFS= read -r f; do case "$f" in */) rmdir -- "$f" 2>/dev/null || :;; *) rm -f -- "$f";; esac; done`
	return fmt.Sprintf(`{ tar -tf %[1]s | LC_ALL=C sort >"$receipt.new" && tar -tf %[2]s | LC_ALL=C sort >"$receipt.old" &&
			LC_ALL=C comm -23 "$receipt.new" "$receipt.old" | LC_ALL=C sort -r >"$receipt.added" &&
			%[3]ssh -c %[4]s sh %[5]s <"$receipt.added" 9>&-; } || exit %[6]d
		rm -f "$receipt.new" "$receipt.old" "$receipt.added"`,
		p.lock.archive(p.revision), p.lock.archive(p.expected), as, shellquote.Quote(remove),
		shellquote.Quote(p.svc.Deploy.Path), exitReceiptUnknown)
}

// check exits unless the box runs the revision the action replaces or the
// one it ships.
func (p *deployServicePlan) check() (string, error) {
	probe, err := deploy.PreviousCommand(p.svc)
	if err != nil {
		return "", err
	}
	if c := p.compose; c != nil {
		return fmt.Sprintf(`cur=$(%s </dev/null 9>&-); [ "$cur" = %s ] || { [ -n "$cur" ] && [ "$cur" = "$(docker image inspect -f '{{.Id}}' %s </dev/null 2>/dev/null 9>&-)" ]; } || exit %d; `,
			shellquote.Join(probe), c.replacedImage, shellquote.Quote(c.image), exitSuperseded), nil
	}
	return fmt.Sprintf(`cur=$(%s </dev/null 9>&-); [ "$cur" = %s ] || [ "$cur" = %s ] || exit %d; `,
		shellquote.Join(probe), p.expected, p.revision, exitSuperseded), nil
}

// operation is the shell of apply, undo or status, to run after open. Apply
// writes the marker, as a deploy does, so a newer deploy supersedes this one
// and undo refuses to revert it.
func (p *deployServicePlan) operation(name string) (string, error) {
	l := p.lock
	if p.compose != nil && name != "status" {
		return p.composeOperation(name)
	}
	switch name {
	case "status":
		return `hp_last; printf '%s\n' "${last:-not_applied}"`, nil
	case "undo":
		return fmt.Sprintf(`hp_last
	case "$last" in
		applied\ *)
			[ "$(cut -d' ' -f3 "%[1]s" 2>/dev/null)" = %[2]s ] || exit %[3]d
			[ -f %[4]s ] && [ -f %[6]s ] || exit %[5]d
			hp_undo;;
		'') exit %[5]d;;
	esac
	printf '%%s\n' "$last"`, l.markerPath(), l.deployID, exitSuperseded, l.archive(p.expected), exitNotRestorable, l.archive(p.revision)), nil
	}
	probe, err := deploy.PreviousCommand(p.svc)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`hp_last
	if [ -z "$last" ]; then
		[ -f %[1]s ] && [ -f %[2]s ] || exit %[3]d
		[ "$(%[4]s </dev/null 9>&-)" = %[5]s ] || exit %[6]d
		(umask 077; set -C; printf '%%s\n' "$expected" >"$receipt") && sync -f "$receipt" || exit %[7]d
		printf '%%s\n' %[8]s >"%[9]s" && sync -f "%[9]s" || exit %[7]d
		if hp_deploy; then hp_mark applied; else hp_undo; fi
	fi
	printf '%%s\n' "$last"`, l.archive(p.revision), l.archive(p.expected), exitNotRestorable, shellquote.Join(probe), p.expected,
		exitSuperseded, exitReceiptUnknown, shellquote.Quote(l.markerLine()), l.markerPath()), nil
}

func (ctx *Context) runDeployServiceOp(p *deployServicePlan, operation string) (string, *time.Time, error) {
	open, err := p.open()
	if err != nil {
		return "", nil, err
	}
	run, err := p.operation(operation)
	if err != nil {
		return "", nil, err
	}
	argv, err := ctx.boxCommand(p.svc, []string{"sh", "-c", open + run})
	if err != nil {
		return "", nil, err
	}
	out, err := outputTo(argv, ctx.Err)
	if err != nil {
		return "", nil, deployServiceError(err)
	}
	return parseRestartReceipt(out, operation == "status")
}

func (ctx *Context) runDeployServiceGuard(p *deployServicePlan, binding restartReceipt, seen func(state string)) error {
	open, err := p.open()
	if err != nil {
		return err
	}
	check, err := p.check()
	if err != nil {
		return err
	}
	operations := map[string]string{}
	for _, name := range []string{"apply", "status", "undo"} {
		if operations[name], err = p.operation(name); err != nil {
			return err
		}
	}
	argv, err := ctx.boxCommand(p.svc, guardSession(open, check, operations, restoreGuardWindow))
	if err != nil {
		return err
	}
	return streamGuard(argv, ctx.In, ctx.Out, ctx.Err, binding, restoreGuardWindow+10*time.Second, seen)
}

func deployServiceError(err error) error {
	var ee *exec.ExitError
	if errors.As(err, &ee) && ee.ExitCode() == exitSuperseded {
		return &ExitError{Code: exitSuperseded, Err: errors.New("the box no longer runs the expected revision, or a newer deploy replaced this one")}
	}
	return restartError(err)
}

// recordDeployService records a deploy, as deploy does, from the states this
// call's operations returned, in order. On an action with no receipt before,
// an apply that ends applied ships the revision under the action's deploy id,
// and one that answers undone failed and put the replaced revision back; for
// a compose service it records that rollback and its image. An apply that
// answers undone_unhealthy records the same rollback, as deploy does, with
// an error: the replaced image fails its health check too. An undo of an applied action puts back the replaced one. An apply
// undone on request in the same session changed nothing.
func (ctx *Context) recordDeployService(env *registry.Env, p *deployServicePlan, start time.Time, states []string) {
	if len(states) == 0 {
		return
	}
	first, final := states[0], states[len(states)-1]
	id, rev, err := "", p.expected, error(nil)
	rolledBackTo, rolledBack := "", false
	if p.compose != nil {
		rolledBackTo = p.compose.replacedImage
	}
	switch {
	case p.last == "" && first == "undone":
		err = errors.New("the deploy failed; the revision it replaced was put back")
		rolledBack = rolledBackTo != ""
	case p.last == "" && first == "undone_unhealthy":
		err = errors.New("the deploy failed; the image it replaced was put back and fails its health check too")
		rolledBack = rolledBackTo != ""
	case p.last == "" && final == "applied":
		id, rev, rolledBackTo = p.lock.deployID, p.revision, ""
	case p.last == "applied" && final == "undone":
		rolledBackTo = ""
	case p.last == "applied" && final == "undone_unhealthy":
		err, rolledBackTo = errors.New("the undo put back the image the deploy replaced, which fails its health check"), ""
	default:
		return
	}
	plan := &deploy.Plan{Archive: &deploy.Archive{Rev: rev}}
	recordDeploy(ctx, env, p.svc, plan, start, err, rolledBackTo, rolledBack, recordOpts{ID: id})
}
