package cli

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/metrics"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/shellquote"
	"github.com/madelinecameron/houseparty/internal/ui"
)

const (
	// drainPoll is how often a drain asks the service whether it is ready.
	drainPoll = 5 * time.Second
	// drainAnswer bounds each drain, ready and resume call. A service that
	// does not answer drain in time gets no wait.
	drainAnswer = 10 * time.Second
	// exitDrainDeferred is the box shell's exit when a deploy gave up
	// waiting for the service to finish its work.
	exitDrainDeferred = 83
	// ExitDeferred is deploy's exit code when it was deferred.
	ExitDeferred = 7
)

// drainStep is the drain a restart or deploy runs on the box, under the
// deploy lock, before it stops the service.
type drainStep struct {
	ref     registry.Ref
	restart *registry.Restart
	// target is the unit or container watched for exiting by itself; a zero
	// target watches nothing.
	target restartTarget
	// deferOnTimeout stops a deploy when wait ends with work still running.
	// A repair restarts anyway.
	deferOnTimeout bool
}

func newDrainStep(env *registry.Env, svc *registry.Service, target restartTarget, deferOnTimeout bool) *drainStep {
	if !svc.Restart.Drains() {
		return nil
	}
	return &drainStep{
		ref:     registry.Ref{Project: env.Project, Env: env.Env, Service: svc.Name},
		restart: svc.Restart, target: target, deferOnTimeout: deferOnTimeout,
	}
}

// probeCommand is the shell command that runs p on the box. post sends a POST
// to a URL, which drain and resume use; ready GETs it.
func probeCommand(p *registry.Probe, post bool) string {
	secs := fmt.Sprintf("%d", int(drainAnswer.Seconds()))
	if p.URL != "" {
		if post {
			return shellquote.Join([]string{"curl", "-fsS", "-m", secs, "-X", "POST", "-o", "/dev/null", "--", p.URL})
		}
		return shellquote.Join([]string{"curl", "-fsS", "-m", secs, "--", p.URL})
	}
	return shellquote.Join([]string{"timeout", "-k", "2", secs, "sh", "-c", p.Cmd})
}

// exited is a shell condition that holds when the watched unit or container
// has stopped by itself.
func (d *drainStep) exited() string {
	t := d.target
	switch {
	case t.unit == "":
		return "false"
	case t.dir == "":
		read := shellquote.Join([]string{"systemctl", "show", "--property=ActiveState", "--value", "--", t.unit})
		return fmt.Sprintf(`case "$(%s </dev/null 2>/dev/null 9>&-)" in inactive|failed) true;; *) false;; esac`, read)
	}
	// Every replica must have stopped.
	read := fmt.Sprintf(`cd %s && ids=$(docker compose ps -a -q %s) && [ -n "$ids" ] && docker inspect -f '{{.State.Status}}' $ids`,
		shellquote.Quote(t.dir), shellquote.Quote(strings.TrimPrefix(t.unit, "compose:")))
	return fmt.Sprintf(`states=$( (%s) </dev/null 2>/dev/null 9>&-) && ! printf '%%s\n' "$states" | grep -Evq '^(exited|dead)$'`, read)
}

// answered is a shell condition on $rc, the exit of drain: a URL answers
// with a 2xx, a command by finishing in time, whatever its status.
func answered(p *registry.Probe) string {
	if p.URL != "" {
		return `[ "$rc" = 0 ]`
	}
	return `case "$rc" in 124|126|127|137) false;; *) true;; esac`
}

// readyTrue matches an answer, joined onto one line, whose first key is
// "ready": true.
const readyTrue = `^[[:space:]]*\{[[:space:]]*"ready"[[:space:]]*:[[:space:]]*true[[:space:]]*[,}]`

// shell tells the service a restart is coming and waits until it is ready,
// exits, or wait ends. A service that has already stopped is not drained.
// Once drain is sent, the shell calls resume when it exits, however it exits;
// a restart that went ahead clears that with keepDrained. It prints
// "houseparty: drain <result> <seconds>" on stderr, where drainLog reads it.
// A deploy that defers exits exitDrainDeferred.
func (d *drainStep) shell() string {
	r := d.restart
	name := shellquote.Quote(d.ref.String())
	var b strings.Builder
	fmt.Fprintf(&b, `hp_resume() { %s </dev/null >&2 9>&- || printf 'houseparty: resume of %%s failed\n' %s >&2; }
	drain_result=timeout; waited=0; last=
	if %s; then
		drain_result=exited
	else
		trap 'hp_resume' EXIT; trap 'exit 129' HUP INT TERM
		%s </dev/null >&2 9>&-; rc=$?
		if %s; then
			start=$(date +%%s); deadline=$((start + %d))
			while :; do
				if %s; then drain_result=exited; break; fi
				if ans=$(%s </dev/null 2>/dev/null 9>&-) && printf '%%s' "$ans" | tr -d '\n' | grep -Eq %s; then drain_result=ready; break; fi
				if [ "$ans" != "$last" ]; then printf 'houseparty: waiting for %%s: %%s\n' %s "$ans" >&2; last=$ans; fi
				now=$(date +%%s); [ "$now" -lt "$deadline" ] || break
				pause=%d; [ $((deadline - now)) -ge "$pause" ] || pause=$((deadline - now))
				sleep "$pause" </dev/null 9>&-
			done
			waited=$(($(date +%%s) - start))
		else
			drain_result=no_answer
		fi
	fi
	printf '\nhouseparty: drain %%s %%s\n' "$drain_result" "$waited" >&2; `,
		probeCommand(r.Resume, true), name, d.exited(), probeCommand(r.Drain, true), answered(r.Drain),
		int(r.WaitOrDefault().Seconds()), d.exited(), probeCommand(r.Ready, false), shellquote.Quote(readyTrue), name,
		int(drainPoll.Seconds()))
	if d.deferOnTimeout {
		fmt.Fprintf(&b, `if [ "$drain_result" = timeout ]; then exit %d; fi; `, exitDrainDeferred)
	}
	return b.String()
}

// drainStep is the lock's drain for a deploy over ssh, or nil.
func (l *boxLock) drainStep() *drainStep {
	if l == nil {
		return nil
	}
	return l.drain
}

// budget is the most time shell can take, for a session that must outlast it.
func (d *drainStep) budget() time.Duration {
	if d == nil {
		return 0
	}
	return d.restart.WaitOrDefault() + drainPoll + 3*drainAnswer
}

// keepDrained is the shell a restart runs once it went ahead: the new
// process starts unpaused, so the shell no longer resumes on exit.
func (d *drainStep) keepDrained() string {
	if d == nil {
		return ""
	}
	return "trap - EXIT HUP INT TERM; "
}

// drainLog passes stderr through and keeps the drain line shell prints.
type drainLog struct {
	w      io.Writer
	buf    []byte
	result string
	waited int
}

func (l *drainLog) Write(p []byte) (int, error) {
	l.buf = append(l.buf, p...)
	for {
		i := bytes.IndexByte(l.buf, '\n')
		if i < 0 {
			break
		}
		var result string
		var waited int
		if _, err := fmt.Sscanf(string(l.buf[:i]), "houseparty: drain %s %d", &result, &waited); err == nil {
			l.result, l.waited = result, waited
		}
		l.buf = l.buf[i+1:]
	}
	return l.w.Write(p)
}

// recordDrain pushes the drain's result and wait to the metrics store. A
// session that ended before the drain line records nothing.
func (ctx *Context) recordDrain(d *drainStep, l *drainLog) {
	if d == nil || l == nil || l.result == "" || ctx.PushDrain == nil {
		return
	}
	s := metrics.Drain{Project: d.ref.Project, Env: d.ref.Env, Service: d.ref.Service, Result: l.result,
		Waited: time.Duration(l.waited) * time.Second, Time: now(ctx).UTC()}
	if err := ctx.PushDrain(s); err != nil {
		fmt.Fprintln(ctx.Err, ui.Warn("could not push drain metrics: "+err.Error()))
	}
}

// errDrainDeferred is deployOne's error for a deploy its drain deferred.
var errDrainDeferred = errors.New("deferred by the drain")

// drainDeferred reports whether a box shell deferred its deploy: it exited
// exitDrainDeferred after a drain that may defer printed a timeout.
func drainDeferred(err error, d *drainStep, l *drainLog) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() == exitDrainDeferred &&
		d != nil && d.deferOnTimeout && l != nil && l.result == "timeout"
}

// outputTo runs argv and returns its stdout; stderr goes to w.
func outputTo(argv []string, w io.Writer) (string, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Stderr = w
	out, err := cmd.Output()
	return string(out), err
}
