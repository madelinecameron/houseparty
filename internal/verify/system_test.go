package verify

import (
	"bytes"
	"os"
	"os/exec"
	"syscall"
	"testing"
	"time"
)

func TestExecRunnerPassesExitCode(t *testing.T) {
	res, err := ExecRunner{}.Run(t.TempDir(), []string{"sh", "-c", "exit 3"}, os.Environ(), &bytes.Buffer{}, &bytes.Buffer{}, nil)
	if err != nil || res.Code != 3 || res.Signal != 0 {
		t.Fatalf("%+v %v", res, err)
	}
}

func TestExecRunnerForwardsSignalAndKillsGroup(t *testing.T) {
	dir := t.TempDir()
	sigs := make(chan os.Signal, 1)
	// The child ignores TERM, so only the kill after the grace period ends it.
	script := `trap '' TERM; sleep 30 & echo $! > child.pid; wait`
	go func() {
		for range 50 {
			if _, err := os.Stat(dir + "/child.pid"); err == nil {
				break
			}
			time.Sleep(20 * time.Millisecond)
		}
		sigs <- syscall.SIGTERM
	}()
	start := time.Now()
	res, err := ExecRunner{Grace: 200 * time.Millisecond}.Run(dir, []string{"sh", "-c", script}, os.Environ(), &bytes.Buffer{}, &bytes.Buffer{}, sigs)
	if err != nil || res.Signal != syscall.SIGTERM {
		t.Fatalf("%+v %v", res, err)
	}
	if time.Since(start) > 10*time.Second {
		t.Fatal("runner waited for the child instead of killing the group")
	}
	pid, _ := os.ReadFile(dir + "/child.pid")
	if len(pid) > 0 {
		time.Sleep(100 * time.Millisecond)
		if exec.Command("kill", "-0", string(bytes.TrimSpace(pid))).Run() == nil {
			t.Fatal("grandchild survived the group kill")
		}
	}
}

func TestSlotsLimitConcurrency(t *testing.T) {
	s := Slots{Dir: t.TempDir(), N: 2, Every: 10 * time.Millisecond}
	r1, err := s.Acquire(nil)
	if err != nil {
		t.Fatal(err)
	}
	r2, err := s.Acquire(nil)
	if err != nil {
		t.Fatal(err)
	}
	waited := make(chan struct{}, 1)
	got := make(chan func(), 1)
	go func() {
		r3, _ := s.Acquire(func() { waited <- struct{}{} })
		got <- r3
	}()
	select {
	case <-waited:
	case <-time.After(2 * time.Second):
		t.Fatal("third run did not wait")
	}
	r1()
	select {
	case r3 := <-got:
		r3()
	case <-time.After(2 * time.Second):
		t.Fatal("third run did not get the freed slot")
	}
	r2()
}
