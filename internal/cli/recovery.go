package cli

import (
	"context"
	"fmt"
	"os/exec"
	"time"

	"github.com/madelinecameron/houseparty/internal/deploy"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/shellquote"
)

const recoveryWriteTimeout = 5 * time.Second

type recoverySource struct {
	revision string
	probe    []string
}

func (l *boxLock) prepareRecovery(svc *registry.Service, previous string) {
	if l.restartUnit == "" || l.revision == previous || svc.Deploy == nil || svc.Deploy.Method != "files" || !svc.Deploy.Rollback {
		return
	}
	before, err := deploy.ParsePrevious(svc, previous)
	if err != nil || before == "" {
		return
	}
	revision, err := deploy.ParsePrevious(svc, l.revision)
	if err != nil || revision == "" {
		return
	}
	probe, err := deploy.PreviousCommand(svc)
	if err == nil {
		l.recovery = &recoverySource{revision: before, probe: probe}
	}
}

func (l *boxLock) recoveryPath() string { return boxStateDir + "/" + l.key + ".recovery" }

func (l *boxLock) readRecoveryPath() string {
	return fmt.Sprintf(`evidence="%s"; [ ! -L "$evidence" ] && { [ ! -e "$evidence" ] || [ -f "$evidence" ]; } || exit %d; `,
		l.recoveryPath(), exitWatchIncomplete)
}

func writeRecovery() string {
	return `umask 077
		tmp=$(mktemp "$evidence.XXXXXX") || exit 1
		trap 'rm -f "$tmp"' 0
		printf '%s\n%s\n' "$binding" "$state" >"$tmp" &&
			sync -f "$tmp" && mv -f "$tmp" "$evidence"`
}

// captureRecovery runs before the deploy replaces its predecessor marker.
func (l *boxLock) captureRecovery() string {
	previous := shellquote.Quote(l.recovery.revision)
	return "( " + l.readMarkerFields() + l.readRecoveryPath() + fmt.Sprintf(`
		[ "$ref" = %s ] && [ "$watch" = %s ] && [ "$rev" = %s ] || exit %d
		case "$attempt" in *[!0-9a-f]*) exit %d;; esac
		[ "${#attempt}" -eq 16 ] && [ "$attempt" != %s ] || exit %d
		installed=$(%s </dev/null 9>&-) && [ "$installed" = %s ] || exit %d
		binding=$(printf 'v1 %%s %%s %%s %%s %%s %%s' "$ref" %s %s "$attempt" "$rev" %s)
		state=pending
		`, shellquote.Quote(l.service), shellquote.Quote("passed:"+l.restartUnit), previous, exitWatchIncomplete,
		exitWatchIncomplete, shellquote.Quote(l.deployID), exitWatchIncomplete,
		shellquote.Join(l.recovery.probe), previous, exitWatchIncomplete,
		shellquote.Quote(l.deployID), shellquote.Quote(l.revision), shellquote.Quote(l.restartUnit)) +
		writeRecovery() + " ) >/dev/null 2>&1 || :; "
}

func (l *boxLock) attestRollbackFailure(finished time.Time) []string {
	at := finished.UTC().Format(time.RFC3339Nano)
	cmd := l.acquire("-n", true) + l.checkMarker("pending") + l.readRecoveryPath()
	cmd += fmt.Sprintf(`[ -f "$evidence" ] || exit %d
		{ IFS=' ' read -r version target failed current predecessor previous unit extra &&
			IFS= read -r state && ! IFS= read -r trailing; } <"$evidence" &&
			[ -z "$extra$trailing" ] && [ "$version" = v1 ] && [ "$state" = pending ] &&
			[ "$target" = "$ref" ] && [ "$failed" = "$attempt" ] && [ "$current" = "$rev" ] &&
			[ "$rev" = %s ] && [ "$previous" = %s ] && [ "$unit" = %s ] || exit %d
		case "$predecessor" in *[!0-9a-f]*) exit %d;; esac
		[ "${#predecessor}" -eq 16 ] && [ "$predecessor" != "$attempt" ] || exit %d
		binding=$(printf 'v1 %%s %%s %%s %%s %%s %%s' "$target" "$failed" "$current" "$predecessor" "$previous" "$unit")
		state=%s
		`, exitWatchIncomplete, shellquote.Quote(l.revision), shellquote.Quote(l.recovery.revision),
		shellquote.Quote(l.restartUnit), exitWatchIncomplete, exitWatchIncomplete,
		exitWatchIncomplete, shellquote.Quote("rollback_failed "+at)) + writeRecovery()
	return []string{"sh", "-c", cmd}
}

func (ctx *Context) writeRollbackEvidence(svc *registry.Service, lock *boxLock, finished time.Time) {
	argv, err := ctx.boxCommand(svc, lock.attestRollbackFailure(finished))
	if err != nil {
		return
	}
	deadline, cancel := context.WithTimeout(context.Background(), recoveryWriteTimeout)
	defer cancel()
	_ = exec.CommandContext(deadline, argv[0], argv[1:]...).Run()
}
