//go:build windows

package verify

import (
	"os"
	"os/exec"
	"syscall"
)

// Windows has no process groups or flock here. houseparty verify is meant for
// Linux workers and macOS; these keep the fleet binary building for Windows.
// The child is killed alone, and slots do not limit concurrent runs.

func newProcessGroup(*exec.Cmd) {}

func signalGroup(cmd *exec.Cmd, _ syscall.Signal) {
	_ = cmd.Process.Kill()
}

func tryLock(*os.File) bool { return true }

func unlock(*os.File) {}
