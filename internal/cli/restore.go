package cli

import (
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/deploy"
	"github.com/madelinecameron/houseparty/internal/leadtime"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/shellquote"
)

const (
	restoreGuardWindow = 15 * time.Minute

	exitNotRestorable = 84
	exitNotGuarded    = 85
	exitMigrations    = 88

	migrationsChanged   = "migrations:changed"
	migrationsUnchanged = "migrations:unchanged"
	migrationsUnknown   = "migrations:unknown"
)

const restoreUsage = "<project> <env> <service> <expected-deploy-id> <action-id> [--undo | --status | --guard --expect-unit <unit>] [--on-box]"

var cmdRestoreService = &Command{
	Name:  "restore-service",
	Args:  restoreUsage,
	Short: "Put a service back on its last good revision",
	Long: `Acts only when the named deploy is still the newest one on the box, its watch
ended with a failed rollback, and the box recorded the deploy before it as one
that passed its watch. It covers the services restart-service covers, when
they set deploy.rollback: true. The revision comes from the box: the kept
archive of a files deploy, or the image of a compose service.
On a production machine it changes nothing and exits 88 unless
deploy.migrations is none, or the failed deploy changed no file it names.
When the restore command fails, the revision it replaced is put back and the
receipt says undone (exit 3).
--undo puts back the revision the same action replaced.
--status reads the action receipt without changing the service.
--guard with --json and --expect-unit opens a lock session for up to fifteen
minutes. Send check, apply or status, undo, and release on separate lines.
--on-box runs the box commands here instead of over ssh. It is refused unless
this host is the service's machine.
--dry-run prints the planned request without connecting to the box.
Repeating an action ID returns its receipt. An unfinished receipt blocks replay.`,
	Run: runRestoreService,
}

// restorePlan is what one action may put back and what it replaces, read from
// the box before the lock and checked again under it.
type restorePlan struct {
	lock     *boxLock
	svc      *registry.Service
	action   string
	evidence string
	good     string
	replaced string
	// migrations is what the failed deploy's marker records about
	// deploy.migrations, "" for a marker from before it.
	migrations string
	tag        string // the image a compose ref named, "" when it named none
}

func notRestorable(format string, args ...any) error {
	return &ExitError{Code: exitNotRestorable, Err: fmt.Errorf(format, args...)}
}

func migrationsRefusal(format string, args ...any) error {
	return &ExitError{Code: exitMigrations, Err: fmt.Errorf(format, args...)}
}

// migrationsMark is what a deploy records in its marker: whether the commit a
// files deploy ships changed a file deploy.migrations names since previous,
// the commit it replaces. It is unknown when either commit or the globs are
// missing. A compose deploy starts unknown; composeMigrations sets it once the
// new version runs.
func migrationsMark(m *registry.Migrations, a *deploy.Archive, previous string, git deploy.Git) string {
	if m == nil || m.None || a == nil || a.Rev == "" || previous == "" {
		return migrationsUnknown
	}
	if previous == a.Rev {
		return migrationsUnchanged
	}
	out, err := git(a.Checkout, "diff", "--name-only", "-z", previous, a.Rev)
	if err != nil {
		return migrationsUnknown
	}
	return migrationsIn(m, strings.Split(string(out), "\x00"))
}

// migrationsIn is migrationsChanged when one of files matches m.
func migrationsIn(m *registry.Migrations, files []string) string {
	for _, file := range files {
		if file != "" && m.Matches(file) {
			return migrationsChanged
		}
	}
	return migrationsUnchanged
}

// composeMigrations records in the pending marker of a compose deploy whether
// the source commit it now runs changed a file deploy.migrations names since
// before, the commit that ran before it. Both are read as provenance reads
// them, and compared on GitHub. When either cannot be read, the marker keeps
// migrations:unknown.
func (ctx *Context) composeMigrations(svc *registry.Service, lock *boxLock, before string) {
	after, err := ctx.deployedRevision(svc)
	if err != nil || after == "" {
		return
	}
	mark := migrationsUnchanged
	if after != before {
		repo, ok := leadtime.GitHubRepo(svc.Source.Repo)
		if !ok || ctx.ChangedFiles == nil {
			return
		}
		files, err := ctx.ChangedFiles(repo, before, after)
		if err != nil {
			return
		}
		mark = migrationsIn(svc.Deploy.Migrations, files)
	}
	argv, err := ctx.boxCommand(svc, lock.recordMigrations(mark))
	if err == nil {
		_, _ = output(argv)
	}
}

func githubChangedFiles(repo, base, head string) ([]string, error) {
	c, cancel := context.WithTimeout(context.Background(), leadtime.Timeout)
	defer cancel()
	return leadtime.ChangedFiles(c, leadtime.GH, repo, base, head)
}

// parseRestoreFlags returns the operation, the unit a guard expects, and
// whether the box is this host.
func parseRestoreFlags(flags []string) (operation, unit string, onBox bool, err error) {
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
	case len(flags) == 3 && flags[0] == "--guard" && flags[1] == "--expect-unit" && flags[2] != "":
		return "guard", flags[2], onBox, nil
	}
	return "", "", false, errors.New("need " + restoreUsage)
}

func runRestoreService(ctx *Context, args []string) error {
	if len(args) < 5 {
		return errors.New("need " + restoreUsage)
	}
	operation, unit, onBox, err := parseRestoreFlags(args[5:])
	if err != nil {
		return err
	}
	if operation == "guard" && (!ctx.JSON || ctx.DryRun) {
		return errors.New("--guard requires --json and a live connection to the configured service")
	}
	m, lock, err := ctx.guardedService("restore-service", args)
	if err != nil {
		return err
	}
	if onBox {
		if err := ctx.useThisBox(m.Service); err != nil {
			return err
		}
	}
	if !m.Service.Deploy.Rollback {
		return notRestorable("%s does not set deploy.rollback, so its old revisions may not be safe to run again", lock.service)
	}
	changes := operation == "apply" || operation == "guard"
	if changes && lock.production && m.Service.Deploy.Migrations == nil {
		return migrationsRefusal("%s runs on a production machine and does not set deploy.migrations", lock.service)
	}
	if operation == "guard" && unit != lock.restartUnit {
		return fmt.Errorf("%s expected unit differs from the registry", lock.service)
	}
	r := restartReceipt{State: "planned", ActionID: args[4], Service: lock.service, ExpectedDeployID: lock.deployID, Unit: lock.restartUnit}
	if !ctx.DryRun {
		p, err := ctx.planRestore(m.Service, lock, r.ActionID)
		if err != nil {
			return err
		}
		r.Revision, r.Replaced = p.good, p.replaced
		if changes && lock.production && !m.Service.Deploy.Migrations.None && p.migrations != migrationsUnchanged {
			return migrationsRefusal("%s: deploy %s may have changed its migrations since %s, so that revision may not run on the database", lock.service, lock.deployID, p.good)
		}
		if operation == "guard" {
			return ctx.runRestoreGuard(p, r)
		}
		if r.State, r.AppliedAt, err = ctx.runRestore(p, operation); err != nil {
			return err
		}
	}
	if ctx.JSON {
		if err := ctx.writeJSON(r); err != nil {
			return err
		}
	} else {
		fmt.Fprintf(ctx.Out, "%s %s on %s (%s, deploy %s)\n", r.State, r.Unit, r.Service, r.ActionID, r.ExpectedDeployID)
	}
	if operation == "apply" && r.State == "undone" {
		return &ExitError{Code: ExitRolledBack, Err: errors.New("the restore did not stay in place; the revision it replaced was put back")}
	}
	return nil
}

func (ctx *Context) runRestore(p *restorePlan, operation string) (string, *time.Time, error) {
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
		return "", nil, restartError(err)
	}
	return parseRestartReceipt(out, operation == "status")
}

func (ctx *Context) runRestoreGuard(p *restorePlan, binding restartReceipt) error {
	open, err := p.open()
	if err != nil {
		return err
	}
	operations := map[string]string{}
	for _, name := range []string{"apply", "status", "undo"} {
		if operations[name], err = p.operation(name); err != nil {
			return err
		}
	}
	argv, err := ctx.boxCommand(p.svc, guardSession(open, p.held(), operations, restoreGuardWindow))
	if err != nil {
		return err
	}
	return streamRestartGuard(argv, ctx.In, ctx.Out, ctx.Err, binding, restoreGuardWindow+10*time.Second)
}

// receipt is where the box keeps the action's receipt, as a shell word.
func (p *restorePlan) receipt() string {
	return fmt.Sprintf(`"%s/restore-%x.receipt"`, boxStateDir, sha256.Sum256([]byte(p.action)))
}

// planRestore reads the marker, the rollback evidence, the action's receipt
// and what the service runs, and refuses what no restore may touch.
func (ctx *Context) planRestore(svc *registry.Service, lock *boxLock, action string) (*restorePlan, error) {
	p := &restorePlan{lock: lock, svc: svc, action: action}
	probe, err := deploy.PreviousCommand(svc)
	if err != nil {
		return nil, err
	}
	tag := ":"
	if svc.Deploy.Method == "compose" {
		tag = deploy.TagCommand(svc)
	}
	reads := []string{
		`cat "` + lock.markerPath() + `"`, `cat "` + lock.recoveryPath() + `"`, "cat " + p.receipt(), shellquote.Join(probe), tag,
	}
	var script strings.Builder
	for _, read := range reads {
		fmt.Fprintf(&script, `( %s ) </dev/null 2>/dev/null; printf '\n--houseparty--\n'; `, read)
	}
	out, err := ctx.onBox(svc, []string{"sh", "-c", script.String()})
	if err != nil {
		return nil, fmt.Errorf("read the box before a restore: %w", err)
	}
	parts := strings.Split(out, "\n--houseparty--\n")
	if len(parts) != len(reads)+1 {
		return nil, errors.New("read the box before a restore: incomplete answer")
	}
	for i := range parts {
		parts[i] = strings.TrimSpace(parts[i])
	}
	p.evidence = parts[1]
	if err := p.readEvidence(parts[0]); err != nil {
		return nil, err
	}
	if parts[2] != "" {
		return p, p.readReceipt(parts[2])
	}
	if p.replaced, err = deploy.ParsePrevious(svc, parts[3]); err != nil || p.replaced == "" {
		return nil, notRestorable("%s: the revision it runs now cannot be read, so a restore could not be undone", lock.service)
	}
	if named, err := deploy.ParsePrevious(svc, parts[4]); err == nil {
		p.tag = named
	}
	return p, nil
}

// readEvidence takes the last good revision from the evidence a failed
// rollback of the expected deploy left on the box.
func (p *restorePlan) readEvidence(marker string) error {
	l := p.lock
	f := strings.Fields(marker)
	if len(f) < 3 || f[0] != l.service || f[2] != l.deployID {
		return &ExitError{Code: exitSuperseded, Err: fmt.Errorf("%s: the box does not name deploy %s as its newest", l.service, l.deployID)}
	}
	binding, state, _ := strings.Cut(p.evidence, "\n")
	e := strings.Fields(binding)
	if len(f) == 5 {
		p.migrations = f[4]
	}
	if len(f) < 4 || len(f) > 5 || f[3] != "pending:"+l.restartUnit || len(e) != 7 || e[0] != "v1" || e[1] != l.service ||
		e[2] != l.deployID || e[3] != f[1] || e[6] != l.restartUnit || !strings.HasPrefix(state, "rollback_failed ") {
		return notRestorable("%s: deploy %s has no recorded failed rollback with a last good revision", l.service, l.deployID)
	}
	good, err := deploy.ParsePrevious(p.svc, e[5])
	if err != nil || good == "" {
		return notRestorable("%s: the recorded last good revision is not one houseparty can put back", l.service)
	}
	p.good = good
	return nil
}

func (p *restorePlan) readReceipt(receipt string) error {
	unknown := &ExitError{Code: exitReceiptUnknown, Err: errors.New("restore receipt is incomplete, mismatched or unknown")}
	lines := strings.Split(receipt, "\n")
	if len(lines) < 2 || lines[0] != p.header() {
		return unknown
	}
	f := strings.Fields(lines[1])
	if len(f) != 3 || f[0] != "replaced" {
		return unknown
	}
	var err error
	if p.replaced, err = deploy.ParsePrevious(p.svc, f[1]); err != nil {
		return unknown
	}
	if f[2] != "-" {
		if p.tag, err = deploy.ParsePrevious(p.svc, f[2]); err != nil {
			return unknown
		}
	}
	return nil
}

func (p *restorePlan) header() string {
	return strings.Join([]string{"v1", p.lock.service, p.lock.deployID, p.lock.restartUnit, p.good}, " ")
}

func (p *restorePlan) replacedLine() string {
	tag := p.tag
	if tag == "" {
		tag = "-"
	}
	return "replaced " + p.replaced + " " + tag
}

// held exits unless the marker and the evidence still say what the plan read.
func (p *restorePlan) held() string {
	return p.lock.checkMarker("pending") + p.lock.readRecoveryPath() +
		fmt.Sprintf(`[ "$(cat "$evidence")" = %s ] || exit %d; `, shellquote.Quote(p.evidence), exitWatchIncomplete)
}

// open takes the lock and defines the functions the operations share. The
// receipt's lines are the binding, what the restore replaced, then applied,
// undoing and undone as they happen.
func (p *restorePlan) open() (string, error) {
	good, err := deploy.RestoreOnBox(p.svc, p.good, "", p.lock.archive(p.good))
	if err != nil {
		return "", err
	}
	back, err := deploy.RestoreOnBox(p.svc, p.replaced, p.tag, p.lock.archive(p.replaced))
	if err != nil {
		return "", err
	}
	return p.lock.acquire("-n", true) + p.held() + fmt.Sprintf(`receipt=%[1]s; expected=%[2]s; replaced=%[3]s
	hp_last() {
		last=
		[ -e "$receipt" ] || [ -L "$receipt" ] || return 0
		[ -f "$receipt" ] && [ ! -L "$receipt" ] || exit %[4]d
		{ IFS= read -r binding && IFS= read -r was; } <"$receipt" &&
		[ "$binding" = "$expected" ] && [ "$was" = "$replaced" ] || exit %[4]d
		last=$(sed -n '3,$p' "$receipt" | tail -n 1)
		case "$last" in applied\ *|undone\ *) ;; *) exit %[4]d;; esac
	}
	hp_mark() {
		at=$(date -u '+%%Y-%%m-%%dT%%H:%%M:%%S.%%NZ') && printf '%%s %%s\n' "$1" "$at" >>"$receipt" && sync -f "$receipt" || exit %[4]d
		last="$1 $at"
	}
	hp_restore() { sh -c %[5]s </dev/null >&2 9>&-; }
	hp_undo() {
		printf 'undoing\n' >>"$receipt" && sync -f "$receipt" || exit %[4]d
		sh -c %[6]s </dev/null >&2 9>&- || exit %[4]d
		hp_mark undone
	}
	`, p.receipt(), shellquote.Quote(p.header()), shellquote.Quote(p.replacedLine()), exitReceiptUnknown,
		shellquote.Quote(good), shellquote.Quote(back)), nil
}

// operation is the shell of apply, undo or status, to run after open.
func (p *restorePlan) operation(name string) (string, error) {
	switch name {
	case "status":
		return `hp_last; printf '%s\n' "${last:-not_applied}"`, nil
	case "undo":
		return fmt.Sprintf(`hp_last
	case "$last" in applied\ *) hp_undo;; '') exit %d;; esac
	printf '%%s\n' "$last"`, exitNotRestorable), nil
	}
	probe, err := deploy.PreviousCommand(p.svc)
	if err != nil {
		return "", err
	}
	available := fmt.Sprintf("[ -f %s ] && [ -f %s ]", p.lock.archive(p.good), p.lock.archive(p.replaced))
	if p.svc.Deploy.Method == "compose" {
		available = shellquote.Join([]string{"docker", "image", "inspect", p.good, p.replaced}) + " </dev/null >/dev/null 2>&1 9>&-"
	}
	return fmt.Sprintf(`hp_last
	if [ -z "$last" ]; then
		%[1]s || exit %[2]d
		[ "$(%[3]s </dev/null 9>&-)" = %[4]s ] || exit %[2]d
		(umask 077; set -C; printf '%%s\n' "$expected" "$replaced" >"$receipt") && sync -f "$receipt" || exit %[5]d
		if hp_restore; then hp_mark applied; else hp_undo; fi
	fi
	printf '%%s\n' "$last"`, available, exitNotRestorable, shellquote.Join(probe), shellquote.Quote(p.replaced), exitReceiptUnknown), nil
}
