package cli

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"os/exec"
	"slices"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/shellquote"
)

const (
	restartGuardWindow = 5 * time.Minute
	exitGuardProtocol  = 81
	exitGuardDeadline  = 82
)

func (l *boxLock) restartGuard(actionID string, window time.Duration) []string {
	session := l.acquire("-n", true) + l.checkMarker("passed") + l.restartBinding(actionID)
	session += fmt.Sprintf(`if [ -e "$receipt" ] || [ -L "$receipt" ]; then
		[ -f "$receipt" ] && [ ! -L "$receipt" ] &&
		IFS= read -r binding <"$receipt" && [ "$binding" = "$expected" ] || exit %d
	fi; `, exitReceiptUnknown)
	return guardSession(session, l.checkMarker("passed"), map[string]string{
		"apply": l.restartOperation(false), "status": l.restartOperation(true),
	}, window)
}

// guardSession is a remote shell that runs open, prints "ready" and answers
// one request a line: check runs check again, release ends the session, and
// each of operations runs its shell. A session runs one of apply and status,
// and one undo.
func guardSession(open, check string, operations map[string]string, window time.Duration) []string {
	var arms strings.Builder
	for _, name := range slices.Sorted(maps.Keys(operations)) {
		once := "issued"
		if name == "undo" {
			once = "undone"
		}
		fmt.Fprintf(&arms, `%s)
				[ "$%s" = 0 ] || exit %d
				%s=1
				(
					%s
				) || exit $?;;
			`, name, once, exitGuardProtocol, once, operations[name])
	}
	session := open + fmt.Sprintf(`printf 'ready\n'
	issued=0; undone=0
	while IFS= read -r request; do
		case "$request" in
			check) %s printf 'ready\n';;
			release) printf 'released\n'; exit 0;;
			%s*) exit %d;;
		esac
	done
	exit %d`, check, arms.String(), exitGuardProtocol, exitGuardProtocol)
	return []string{"sh", "-c", fmt.Sprintf(
		`command -v timeout >/dev/null 2>&1 || { echo 'restart guard requires timeout on this box' >&2; exit %d; }
	exec timeout -k 2s %.3fs sh -c %s`,
		exitLockUnavailable, window.Seconds(), shellquote.Quote(session))}
}

func (ctx *Context) runRestartGuard(svc *registry.Service, lock *boxLock, binding restartReceipt) error {
	window := restartGuardWindow + lock.drain.budget()
	argv, err := ctx.boxCommand(svc, lock.restartGuard(binding.ActionID, window))
	if err != nil {
		return err
	}
	log := &drainLog{w: ctx.Err}
	err = streamRestartGuard(argv, ctx.In, ctx.Out, log, binding, window+10*time.Second)
	ctx.recordDrain(lock.drain, log)
	return err
}

func streamRestartGuard(argv []string, in io.Reader, out, stderr io.Writer, binding restartReceipt, window time.Duration) error {
	return streamGuard(argv, in, out, stderr, binding, window, nil)
}

// streamGuard runs a guard session, and passes seen, when set, the state of
// each operation's receipt as the session returns it.
func streamGuard(argv []string, in io.Reader, out, stderr io.Writer, binding restartReceipt, window time.Duration, seen func(state string)) error {
	deadline, cancel := context.WithTimeout(context.Background(), window)
	defer cancel()
	cmd := exec.CommandContext(deadline, argv[0], argv[1:]...)
	cmd.Stderr = stderr
	cmd.WaitDelay = 2 * time.Second
	input, err := cmd.StdinPipe()
	if err != nil {
		return err
	}
	remote, err := cmd.StdoutPipe()
	if err != nil {
		return err
	}
	if err := cmd.Start(); err != nil {
		return err
	}
	defer func() {
		if cmd.ProcessState == nil {
			_ = cmd.Process.Kill()
			_ = cmd.Wait()
		}
	}()
	stopClose := context.AfterFunc(deadline, func() { _ = remote.Close() })
	defer stopClose()
	go relayGuardCommands(input, in)

	enc := json.NewEncoder(out)
	scan := bufio.NewScanner(remote)
	scan.Buffer(make([]byte, 128), 512)
	ready, released, receipts := false, false, 0
	for scan.Scan() {
		r := binding
		line := scan.Text()
		switch {
		case released:
			return guardProtocolError()
		case line == "ready":
			ready = true
			r.State = "ready"
		case line == "released" && ready:
			released = true
			continue
		case ready && receipts < 2:
			r.State, r.AppliedAt, err = parseRestartReceipt(line, true)
			if err != nil {
				return err
			}
			if seen != nil {
				seen(r.State)
			}
			receipts++
		default:
			return guardProtocolError()
		}
		if err := enc.Encode(r); err != nil {
			return err
		}
	}
	if err := scan.Err(); err != nil && deadline.Err() == nil {
		return fmt.Errorf("read restart guard: %w", err)
	}
	err = cmd.Wait()
	if deadline.Err() != nil {
		return guardDeadlineError()
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		switch exit.ExitCode() {
		case 124, 137: // timeout sent TERM or escalated to KILL
			return guardDeadlineError()
		case exitGuardProtocol:
			return guardProtocolError()
		}
	}
	if err != nil {
		return restartError(err)
	}
	if !released {
		return guardProtocolError()
	}
	return nil
}

func relayGuardCommands(remote io.WriteCloser, client io.Reader) {
	defer remote.Close()
	if client == nil {
		return
	}
	lines := bufio.NewReader(client)
	for {
		line, err := lines.ReadSlice('\n')
		if err != nil {
			return
		}
		switch string(line) {
		case "check\n", "apply\n", "status\n", "undo\n", "release\n":
			if _, err := remote.Write(line); err != nil || string(line) == "release\n" {
				return
			}
		default:
			return
		}
	}
}

func guardProtocolError() error {
	return &ExitError{Code: exitGuardProtocol, Err: errors.New("restart guard closed without a valid release")}
}

func guardDeadlineError() error {
	return &ExitError{Code: exitGuardDeadline, Err: errors.New("restart guard deadline expired")}
}
