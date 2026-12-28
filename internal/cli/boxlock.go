package cli

import (
	"errors"
	"fmt"
	"os/exec"
	"regexp"
	"strings"

	"github.com/madelinecameron/houseparty/internal/deploy"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/shellquote"
)

// boxStateDir holds the per-service locks, markers and action receipts in
// the SSH user's home. The deploy directory may belong to deploy.run_as.
const boxStateDir = "$HOME/.houseparty/deploys"

// lockWait is how long a deploy or rollback waits for another one of the
// same service to finish before it gives up.
const lockWait = 600

// Exit codes of the locked shell on the box.
const (
	exitLockTimeout     = 75
	exitSuperseded      = 76
	exitLockUnavailable = 77
	exitWatchIncomplete = 78
)

// boxLock is the per-service lock a deploy or rollback takes on its box, and
// the marker the deploy leaves there so a watch can tell it was superseded.
type boxLock struct {
	key         string // project.env.service; names the lock and marker files
	service     string
	deployID    string
	revision    string
	restartUnit string // systemd unit, or compose:<service> with restartDir
	restartDir  string
	// restartCheck, when set, is the health check a restart must see fail.
	restartCheck string
	// healthyCheck, when set, exits exitStillHealthy when the health check of
	// a production service passes; it runs before the unit's state is read.
	healthyCheck string
	// production is set for a service on a machine of class production.
	production bool
	// migrations is what the deploy records in the marker about
	// deploy.migrations: migrations:changed, :unchanged or :unknown.
	migrations string
	recovery   *recoverySource
	// keep, when set, is the commit whose archive a files deploy keeps on the
	// box for restore-service; replaces is the one it keeps beside it.
	keep, replaces string
	// image, when set, reads the image a compose service runs, which a passed
	// watch writes to the marker as the deploy's revision.
	image []string
	// drain, when set, runs before the deploy or restart stops the service.
	drain *drainStep
	// guard makes the shell refuse, with exitSuperseded, unless the marker
	// still names deployID. A rollback sets it, so it re-reads the box while
	// holding the lock and never reverts a newer deploy.
	guard bool
}

var keyUnsafe = regexp.MustCompile(`[^A-Za-z0-9._-]`)

func newBoxLock(env *registry.Env, svc *registry.Service, deployID string) *boxLock {
	key := keyUnsafe.ReplaceAllString(env.Project+"."+env.Env+"."+svc.Name, "_")
	return &boxLock{key: key, service: registry.Ref{Project: env.Project, Env: env.Env, Service: svc.Name}.String(), deployID: deployID}
}

func (l *boxLock) markerPath() string { return boxStateDir + "/" + l.key + ".marker" }

func (l *boxLock) acquire(wait string, required bool) string {
	lock := boxStateDir + "/" + l.key + ".lock"
	var b strings.Builder
	fmt.Fprintf(&b, `mkdir -p "%s" || exit %d; exec 9>>"%s" || exit %d; `, boxStateDir, exitLockUnavailable, lock, exitLockUnavailable)
	fmt.Fprintf(&b, `if command -v flock >/dev/null 2>&1; then flock %s 9 || { echo %s >&2; exit %d; }; else `,
		wait, shellquote.Quote("houseparty: another operation of "+l.service+" still holds the lock"), exitLockTimeout)
	if required {
		fmt.Fprintf(&b, `exit %d; `, exitLockUnavailable)
	} else {
		fmt.Fprintf(&b, `echo %s >&2; `, shellquote.Quote("houseparty: flock is not installed on this box; running without the deploy lock"))
	}
	b.WriteString("fi; ")
	return b.String()
}

// lockedShell wraps a remote ["sh", "-c", inner] so it runs holding the
// service's flock, after the service's drain when it declares one. A deploy first writes the marker (service, revision,
// deploy id), so a rollback of this deploy, which checks the marker, works
// even when the deploy itself failed half way. A guarded service requires flock.
func lockedShell(cmd []string, l *boxLock) []string {
	inner := cmd[len(cmd)-1]
	marker := l.markerPath()
	var b strings.Builder
	b.WriteString(l.acquire(fmt.Sprintf("-w %d", lockWait), l.restartUnit != "" || (l.drain != nil && !l.guard)))
	// A rollback does not drain: it puts back what a failed deploy replaced.
	// A deferred deploy exits before it writes the marker. A drained deploy
	// resumes the service when it exits, for a deploy that replaced nothing.
	if l.drain != nil && !l.guard {
		b.WriteString(l.drain.shell())
	}
	if l.guard {
		fmt.Fprintf(&b, `cur=$(cut -d' ' -f3 "%s" 2>/dev/null); [ "$cur" = %s ] || { echo "houseparty: %s was deployed again (deploy $cur); not rolling back" >&2; exit %d; }; `,
			marker, shellquote.Quote(l.deployID), l.service, exitSuperseded)
	} else {
		if l.recovery != nil {
			b.WriteString(l.captureRecovery())
		}
		b.WriteString(l.dropArchives())
		fmt.Fprintf(&b, `printf '%%s\n' %s >"%s" || exit 1; `, shellquote.Quote(l.markerLine()), marker)
		if l.restartUnit != "" {
			fmt.Fprintf(&b, `sync -f "%s" || exit %d; `, marker, exitLockUnavailable)
		}
	}
	if l.keep != "" {
		fmt.Fprintf(&b, `%s=%s `, deploy.KeepArchiveEnv, l.archive(l.keep))
	}
	fmt.Fprintf(&b, `sh -c %s 9>&-`, shellquote.Quote(inner))
	return []string{"sh", "-c", b.String()}
}

// markerLine is what a deploy writes to its marker: the service, revision
// and deploy id, then for a guarded unit its pending watch and the migrations
// assessment.
func (l *boxLock) markerLine() string {
	fields := []string{l.service, l.markerRevision(), l.deployID}
	if l.restartUnit != "" {
		fields = append(fields, "pending:"+l.restartUnit)
		if l.migrations != "" {
			fields = append(fields, l.migrations)
		}
	}
	return strings.Join(fields, " ")
}

// markerRevision is the revision a deploy writes to its marker. A compose
// deploy does not know its image before it pulls.
func (l *boxLock) markerRevision() string {
	if l.revision == "" {
		return "-"
	}
	return l.revision
}

func (l *boxLock) readMarkerFields() string {
	return fmt.Sprintf(`marker="%s"; [ -f "$marker" ] && [ ! -L "$marker" ] || exit %d;
		{ IFS=' ' read -r ref rev attempt watch migrations extra && ! IFS= read -r trailing; } <"$marker" &&
		[ -z "$extra$trailing" ] || exit %d; `,
		l.markerPath(), exitWatchIncomplete, exitWatchIncomplete)
}

// checkMarker reads the service, revision, attempt and watch state under the
// canonical lock. A legacy marker has no fourth field to authorize a restart.
func (l *boxLock) checkMarker(state string) string {
	return l.readMarkerFields() + fmt.Sprintf(`
		[ "$ref" = %s ] && [ "$attempt" = %s ] || exit %d;
		[ -n "$rev" ] && [ "$watch" = %s ] || exit %d; `,
		shellquote.Quote(l.service), shellquote.Quote(l.deployID), exitSuperseded,
		shellquote.Quote(state+":"+l.restartUnit), exitWatchIncomplete)
}

func (l *boxLock) completeWatch(retire []string) []string {
	cmd := l.acquire("-n", true) + l.checkMarker("pending")
	if len(retire) > 0 {
		cmd += shellquote.Join(retire) + " 9>&- || exit 1; "
	}
	if l.image != nil {
		cmd += fmt.Sprintf(`image=$(%s </dev/null 2>/dev/null 9>&-); case "$image" in sha256:*) rev=$image;; esac; `, shellquote.Join(l.image))
	}
	cmd += fmt.Sprintf(`tmp=$(mktemp "$marker.XXXXXX") || exit 1
		trap 'rm -f "$tmp"' 0
		printf '%%s %%s %%s %%s%%s\n' "$ref" "$rev" "$attempt" %s "${migrations:+ $migrations}" >"$tmp" &&
		sync -f "$tmp" && mv -f "$tmp" "$marker"`,
		shellquote.Quote("passed:"+l.restartUnit))
	return []string{"sh", "-c", cmd}
}

// recordMigrations sets the migrations field of the deploy's pending marker,
// under the lock.
func (l *boxLock) recordMigrations(mark string) []string {
	cmd := l.acquire("-w 30", true) + l.checkMarker("pending") + fmt.Sprintf(`tmp=$(mktemp "$marker.XXXXXX") || exit 1
		trap 'rm -f "$tmp"' 0
		printf '%%s %%s %%s %%s %%s\n' "$ref" "$rev" "$attempt" "$watch" %s >"$tmp" &&
		sync -f "$tmp" && mv -f "$tmp" "$marker"`, shellquote.Quote(mark))
	return []string{"sh", "-c", cmd}
}

// isSuperseded reports whether a locked shell refused because the marker
// names another deploy.
func isSuperseded(err error) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() == exitSuperseded
}

// readMarker returns the deploy id the service's marker on its box names, or
// "" when the box cannot be reached or has no marker.
func (ctx *Context) readMarker(svc *registry.Service, l *boxLock) string {
	if !svc.Shellable() {
		return ""
	}
	out, err := ctx.onBox(svc, []string{"sh", "-c", fmt.Sprintf(`cat "%s" 2>/dev/null || true`, l.markerPath())})
	if err != nil {
		return ""
	}
	f := strings.Fields(out)
	if len(f) < 3 {
		return ""
	}
	return f[2]
}

// forRollback is the lock a rollback of this deploy takes: the same files,
// guarded by this deploy's id.
func (l *boxLock) forRollback() *boxLock {
	if l == nil {
		return nil
	}
	g := *l
	g.guard = true
	return &g
}
