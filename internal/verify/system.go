package verify

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"
)

// ExecRunner runs the child in its own process group. On a signal it forwards
// it to the group, waits Grace, then kills the group.
type ExecRunner struct{ Grace time.Duration }

func (r ExecRunner) Run(dir string, argv, env []string, stdout, stderr io.Writer, sigs <-chan os.Signal) (Result, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	cmd.Dir, cmd.Env = dir, env
	cmd.Stdout, cmd.Stderr = stdout, stderr
	cmd.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := cmd.Start(); err != nil {
		return Result{}, err
	}
	done := make(chan error, 1)
	go func() { done <- cmd.Wait() }()

	select {
	case err := <-done:
		return exitResult(err)
	case s := <-sigs:
		sig, ok := s.(syscall.Signal)
		if !ok {
			sig = syscall.SIGTERM
		}
		pgid := -cmd.Process.Pid
		_ = syscall.Kill(pgid, sig)
		grace := r.Grace
		if grace == 0 {
			grace = 10 * time.Second
		}
		select {
		case <-done:
		case <-time.After(grace):
			_ = syscall.Kill(pgid, syscall.SIGKILL)
			<-done
		}
		return Result{Signal: sig}, nil
	}
}

func exitResult(err error) (Result, error) {
	if err == nil {
		return Result{}, nil
	}
	var ee *exec.ExitError
	if !errors.As(err, &ee) {
		return Result{}, err
	}
	if ws, ok := ee.Sys().(syscall.WaitStatus); ok && ws.Signaled() {
		return Result{Code: 128 + int(ws.Signal())}, nil
	}
	return Result{Code: ee.ExitCode()}, nil
}

// ExecGit runs git.
type ExecGit struct{}

func (ExecGit) run(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", append([]string{"-C", dir}, args...)...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return strings.TrimSpace(string(out)), nil
}

func (g ExecGit) Head(dir string) (string, error) { return g.run(dir, "rev-parse", "HEAD") }
func (g ExecGit) Tree(dir string) (string, error) { return g.run(dir, "rev-parse", "HEAD^{tree}") }

// TopLevel is the root of the checkout or worktree containing dir.
func (g ExecGit) TopLevel(dir string) (string, error) {
	return g.run(dir, "rev-parse", "--show-toplevel")
}

// Origin is the URL of the origin remote, or "" when there is none.
func (g ExecGit) Origin(dir string) (string, error) {
	out, err := g.run(dir, "remote")
	if err != nil {
		return "", err
	}
	for _, r := range strings.Fields(out) {
		if r == "origin" {
			return g.run(dir, "remote", "get-url", "origin")
		}
	}
	return "", nil
}

func (g ExecGit) Dirty(dir string) (bool, error) {
	cmd := exec.Command("git", "-C", dir, "status", "--porcelain")
	out, err := cmd.Output()
	if err != nil {
		return false, fmt.Errorf("git status: %w", err)
	}
	return DirtyPorcelain(string(out)), nil
}

// DirtyPorcelain reports whether `git status --porcelain` output, run from
// the top level, shows anything outside .verify/.
func DirtyPorcelain(out string) bool {
	for _, line := range strings.Split(out, "\n") {
		if len(line) < 4 {
			continue
		}
		path := strings.Trim(line[3:], `"`)
		if path == ".verify" || path == ".verify/" || strings.HasPrefix(path, ".verify/") {
			continue
		}
		return true
	}
	return false
}

// LocalPorts picks ports the kernel says are free on localhost.
type LocalPorts struct{}

func (LocalPorts) Pick() (int, error) {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return 0, err
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port, nil
}

func (LocalPorts) Free(port int) error {
	l, err := net.Listen("tcp", "127.0.0.1:"+strconv.Itoa(port))
	if err != nil {
		return err
	}
	return l.Close()
}

// GHStatus writes a commit status with `gh api`, which brings its own
// authentication.
func GHStatus(ctx context.Context, repo, sha string, s Status) error {
	cmd := exec.CommandContext(ctx, "gh", "api", "-X", "POST", "repos/"+repo+"/statuses/"+sha,
		"-f", "state="+s.State, "-f", "context="+s.Context, "-f", "description="+s.Description)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("gh api statuses: %w: %s", err, strings.TrimSpace(stderr.String()))
	}
	return nil
}

// Slots limits concurrent runs on one machine with n lock files in Dir. The
// kernel releases a lock when its holder dies, even after kill -9.
type Slots struct {
	Dir   string
	N     int
	Every time.Duration
}

// Acquire takes a free slot, calling waiting once if it has to wait.
func (s Slots) Acquire(waiting func()) (func(), error) {
	if err := os.MkdirAll(s.Dir, 0o755); err != nil {
		return nil, err
	}
	every := s.Every
	if every == 0 {
		every = 2 * time.Second
	}
	told := false
	for {
		for i := range s.N {
			f, err := os.OpenFile(filepath.Join(s.Dir, fmt.Sprintf("verify-%d.lock", i)), os.O_CREATE|os.O_RDWR, 0o644)
			if err != nil {
				return nil, err
			}
			if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
				return func() {
					_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
					_ = f.Close()
				}, nil
			}
			_ = f.Close()
		}
		if !told && waiting != nil {
			waiting()
			told = true
		}
		time.Sleep(every)
	}
}
