package providers

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// fakeSSH makes every ssh call run script locally instead.
func fakeSSH(t *testing.T, script string) *[][]string {
	t.Helper()
	var calls [][]string
	old := sshCommand
	sshCommand = func(args ...string) *exec.Cmd {
		calls = append(calls, args)
		return exec.Command("sh", "-c", script)
	}
	t.Cleanup(func() { sshCommand = old })
	return &calls
}

// guestWithCloudInit runs the remote command locally, with a cloud-init on
// PATH whose `status --wait` exits with code.
func guestWithCloudInit(t *testing.T, code string) {
	t.Helper()
	bin := t.TempDir()
	stub := "#!/bin/sh\nexit " + code + "\n"
	if err := os.WriteFile(filepath.Join(bin, "cloud-init"), []byte(stub), 0o755); err != nil {
		t.Fatal(err)
	}
	old := sshCommand
	sshCommand = func(args ...string) *exec.Cmd {
		cmd := exec.Command("sh", "-c", args[len(args)-1])
		cmd.Env = append(os.Environ(), "PATH="+bin+":/usr/bin:/bin")
		return cmd
	}
	t.Cleanup(func() { sshCommand = old })
}

func TestWaitForCloudInitAcceptsDoneAndRecoverable(t *testing.T) {
	for _, code := range []string{"0", "2"} {
		guestWithCloudInit(t, code)
		if err := waitForCloudInit("operator", "192.0.2.5", time.Minute); err != nil {
			t.Fatalf("cloud-init exit %s: %v", code, err)
		}
	}
}

func TestWaitForCloudInitRunsTheWaitOnTheGuest(t *testing.T) {
	calls := fakeSSH(t, "exit 0")
	if err := waitForCloudInit("operator", "192.0.2.5", time.Minute); err != nil {
		t.Fatal(err)
	}
	last := (*calls)[0][len((*calls)[0])-1]
	if !strings.Contains(last, "cloud-init status --wait") {
		t.Fatalf("remote command = %q", last)
	}
	joined := strings.Join((*calls)[0], " ")
	if !strings.Contains(joined, "ServerAliveInterval=") {
		t.Fatalf("ssh args have no keepalive: %s", joined)
	}
}

func TestWaitForCloudInitReportsAnError(t *testing.T) {
	guestWithCloudInit(t, "1")
	err := waitForCloudInit("operator", "192.0.2.5", time.Minute)
	if err == nil || !strings.Contains(err.Error(), "cloud-init status --long") {
		t.Fatalf("err = %v", err)
	}
}

func TestWaitForCloudInitTimesOut(t *testing.T) {
	fakeSSH(t, "sleep 5")
	start := time.Now()
	err := waitForCloudInit("operator", "192.0.2.5", 200*time.Millisecond)
	if err == nil || !strings.Contains(err.Error(), "still running") {
		t.Fatalf("err = %v", err)
	}
	if time.Since(start) > 3*time.Second {
		t.Fatal("the timeout did not stop the wait")
	}
}

func TestLostSessionIsTellableFromAFailedBootstrap(t *testing.T) {
	fakeSSH(t, "exit 255")
	if err := runBootstrapOverSSH("operator", "192.0.2.5", "true", func(string) {}); !isSSHConnectionLost(err) {
		t.Fatalf("exit 255 should read as a lost session: %v", err)
	}
	fakeSSH(t, "exit 1")
	if err := runBootstrapOverSSH("operator", "192.0.2.5", "true", func(string) {}); err == nil || isSSHConnectionLost(err) {
		t.Fatalf("exit 1 is a failed bootstrap, not a lost session: %v", err)
	}
}

func TestGuestSetupSendsItsInputOnStdin(t *testing.T) {
	dir := t.TempDir()
	var args []string
	old := sshCommand
	sshCommand = func(a ...string) *exec.Cmd {
		args = a
		return exec.Command("sh", "-c", a[len(a)-1])
	}
	t.Cleanup(func() { sshCommand = old })

	s := &GuestSetup{
		Describe: "test setup",
		Script:   "cat >" + filepath.Join(dir, "got"),
		Input:    func() (string, error) { return "s3cret\n", nil },
	}
	if err := runGuestSetup("operator", "192.0.2.5", s); err != nil {
		t.Fatal(err)
	}
	got, _ := os.ReadFile(filepath.Join(dir, "got"))
	if string(got) != "s3cret\n" {
		t.Fatalf("guest got %q on stdin", got)
	}
	if strings.Contains(strings.Join(args, " "), "s3cret") {
		t.Fatalf("the input reached the ssh command line: %v", args)
	}
	if !strings.HasPrefix(args[len(args)-1], "bash -c ") {
		t.Fatalf("remote command = %q", args[len(args)-1])
	}
}

func TestGuestSetupReportsAFailure(t *testing.T) {
	fakeSSH(t, "echo nope >&2; exit 1")
	s := &GuestSetup{Describe: "test setup", Script: "true", Input: func() (string, error) { return "", nil }}
	err := runGuestSetup("operator", "192.0.2.5", s)
	if err == nil || !strings.Contains(err.Error(), "test setup failed") || !strings.Contains(err.Error(), "nope") {
		t.Fatalf("err = %v", err)
	}
}
