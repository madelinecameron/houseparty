package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/registry"
)

func streamingRestartFixture(t *testing.T, window time.Duration) ([]string, restartReceipt, string) {
	t.Helper()
	if _, err := exec.LookPath("timeout"); err != nil {
		t.Skip("timeout is unavailable")
	}
	localSSH(t)
	installRestartFixtures(t)
	box := guardedBoxMark(t, guardDeploy+" passed:job.service")
	lock := &boxLock{key: "proj.prod.job", service: "proj/prod/job", deployID: guardDeploy, restartUnit: guardUnit}
	binding := restartReceipt{ActionID: guardAction, Service: lock.service, ExpectedDeployID: lock.deployID, Unit: guardUnit}
	ctx := &Context{Cfg: &config.Config{}}
	svc := &registry.Service{Name: "job", Host: "box", User: "me", Connect: registry.ConnectSSH}
	argv, err := ctx.boxCommand(svc, lock.restartGuard(guardAction, window))
	if err != nil {
		t.Fatal(err)
	}
	return argv, binding, box
}

func restartTestPipe(t *testing.T) (*os.File, *os.File) {
	t.Helper()
	read, write, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = read.Close()
		_ = write.Close()
	})
	if err := read.SetReadDeadline(time.Now().Add(10 * time.Second)); err != nil {
		t.Fatal(err)
	}
	return read, write
}

func assertCanonicalLock(t *testing.T, box string, held bool) {
	t.Helper()
	file, err := os.Open(filepath.Join(box, "proj.prod.job.lock"))
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	err = syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB)
	if (held && !errors.Is(err, syscall.EWOULDBLOCK)) || (!held && err != nil) {
		t.Fatalf("lock held=%t: acquired or failed unexpectedly: %v", held, err)
	}
}

func guardTestReply(t *testing.T, in *json.Decoder, want restartReceipt, state string) {
	t.Helper()
	var r restartReceipt
	if err := in.Decode(&r); err != nil {
		t.Fatalf("read %s reply: %v", state, err)
	}
	if r.State != state || r.ActionID != want.ActionID || r.Service != want.Service ||
		r.ExpectedDeployID != want.ExpectedDeployID || r.Unit != want.Unit || (r.AppliedAt != nil) != (state == "applied") {
		t.Fatalf("unexpected %s reply: %+v", state, r)
	}
}

func TestRestartGuardRetainsLockAcrossClientChecksAndEffect(t *testing.T) {
	argv, binding, box := streamingRestartFixture(t, 8*time.Second)
	input, client := restartTestPipe(t)
	replies, output := restartTestPipe(t)
	done := make(chan error, 1)
	go func() {
		defer output.Close()
		done <- streamRestartGuard(argv, input, output, io.Discard, binding, 10*time.Second)
	}()

	read := json.NewDecoder(replies)
	send := func(request string) {
		t.Helper()
		if _, err := io.WriteString(client, request+"\n"); err != nil {
			t.Fatal(err)
		}
	}
	guardTestReply(t, read, binding, "ready")
	assertCanonicalLock(t, box, true)
	if n := effects(t); n != 0 {
		t.Fatalf("guard entry performed %d effects", n)
	}
	send("check")
	guardTestReply(t, read, binding, "ready")
	send("apply")
	guardTestReply(t, read, binding, "applied")
	assertCanonicalLock(t, box, true)
	send("check")
	guardTestReply(t, read, binding, "ready")
	assertCanonicalLock(t, box, true)
	send("release")
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	assertCanonicalLock(t, box, false)
	if n := effects(t); n != 1 {
		t.Fatalf("guard performed %d effects, want exactly one", n)
	}
}

func TestRestartGuardRejectsMalformedIncompleteOrRepeatedCommands(t *testing.T) {
	for _, tc := range []struct {
		name, input string
	}{
		{"premature EOF", "check\n"},
		{"partial apply", "apply"},
		{"unknown command", "restart\n"},
		{"NUL byte", "app\x00ly\n"},
		{"CRLF", "apply\r\n"},
		{"second operation", "status\napply\nrelease\n"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			argv, binding, box := streamingRestartFixture(t, 5*time.Second)
			var replies bytes.Buffer
			err := streamRestartGuard(argv, strings.NewReader(tc.input), &replies, io.Discard, binding, 8*time.Second)
			if err == nil || exitCode(err) != exitGuardProtocol {
				t.Fatalf("input %q: %v, replies %s", tc.input, err, &replies)
			}
			if effects(t) != 0 {
				t.Fatalf("unexpected effects from input %q", tc.input)
			}
			assertCanonicalLock(t, box, false)
		})
	}
}

func TestRestartGuardRemoteDeadlineReleasesLock(t *testing.T) {
	argv, binding, box := streamingRestartFixture(t, 2*time.Second)
	input, _ := restartTestPipe(t)
	var replies bytes.Buffer
	before := time.Now()
	err := streamRestartGuard(argv, input, &replies, io.Discard, binding, 8*time.Second)
	if err == nil || exitCode(err) != exitGuardDeadline || time.Since(before) >= 7*time.Second {
		t.Fatalf("remote guard deadline: %v after %v", err, time.Since(before))
	}
	guardTestReply(t, json.NewDecoder(&replies), binding, "ready")
	assertCanonicalLock(t, box, false)
	if effects(t) != 0 {
		t.Fatal("expiry performed an effect")
	}
}

func TestRestartGuardRefusesBoxWithoutTimeout(t *testing.T) {
	t.Setenv("HOME", t.TempDir())
	t.Setenv("PATH", t.TempDir())
	lock := &boxLock{key: "proj.prod.job", service: "proj/prod/job", deployID: guardDeploy, restartUnit: guardUnit}
	argv := lock.restartGuard(guardAction, time.Second)
	argv[0] = "/bin/sh"
	var replies, diagnostic bytes.Buffer
	err := streamRestartGuard(argv, strings.NewReader("apply\n"), &replies, &diagnostic, restartReceipt{}, time.Second)
	if err == nil || exitCode(err) != exitLockUnavailable || replies.Len() != 0 ||
		!strings.Contains(diagnostic.String(), "requires timeout") || effects(t) != 0 {
		t.Fatalf("no timeout: %v, %q, %q", err, &replies, &diagnostic)
	}
}

func TestRestartGuardRechecksMarkerAndRefusesContention(t *testing.T) {
	argv, binding, box := streamingRestartFixture(t, 5*time.Second)
	file, err := os.OpenFile(filepath.Join(box, "proj.prod.job.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		t.Fatal(err)
	}
	defer file.Close()
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		t.Fatal(err)
	}
	var buffered bytes.Buffer
	if err := streamRestartGuard(argv, strings.NewReader("release\n"), &buffered, io.Discard, binding, 8*time.Second); err == nil || exitCode(err) != exitLockTimeout || buffered.Len() != 0 {
		t.Fatalf("ready despite contention: %s %v", &buffered, err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_UN); err != nil {
		t.Fatal(err)
	}
	input, client := restartTestPipe(t)
	replies, output := restartTestPipe(t)
	done := make(chan error, 1)
	go func() {
		defer output.Close()
		done <- streamRestartGuard(argv, input, output, io.Discard, binding, 8*time.Second)
	}()
	guardTestReply(t, json.NewDecoder(replies), binding, "ready")
	guardedBoxMark(t, "bb11111111111111 passed:job.service")
	if _, err := io.WriteString(client, "check\n"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err == nil || exitCode(err) != exitSuperseded {
		t.Fatalf("wrong marker accepted: %v", err)
	}
	assertCanonicalLock(t, box, false)
	if effects(t) != 0 {
		t.Fatal("contention or marker drift performed an effect")
	}
}
