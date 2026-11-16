package deploy

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/madelinecameron/houseparty/internal/registry"
)

func TestRetireCommandIsNilWithoutPaths(t *testing.T) {
	if cmd := RetireCommand(&registry.Service{Deploy: &registry.Deploy{Method: "compose"}}); cmd != nil {
		t.Fatalf("cmd = %v", cmd)
	}
	if cmd := RetireCommand(&registry.Service{}); cmd != nil {
		t.Fatalf("cmd = %v", cmd)
	}
}

func TestRetireCommandDeletesOnlyTheListedPaths(t *testing.T) {
	dir := t.TempDir()
	write := func(name string) string {
		p := filepath.Join(dir, name)
		if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("x"), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	oldEnv := write("old env")
	keep := write("keep.env")
	write("units/a.service")
	gone := filepath.Join(dir, "already-gone")

	svc := &registry.Service{Deploy: &registry.Deploy{
		Method: "compose", Retire: []string{oldEnv, filepath.Join(dir, "units"), gone},
	}}
	cmd := RetireCommand(svc)
	if out, err := exec.Command(cmd[0], cmd[1:]...).CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, p := range []string{oldEnv, filepath.Join(dir, "units")} {
		if _, err := os.Stat(p); !os.IsNotExist(err) {
			t.Errorf("%s must be gone: %v", p, err)
		}
	}
	if _, err := os.Stat(keep); err != nil {
		t.Errorf("a path that is not listed is kept: %v", err)
	}
}

func TestRetireCommandFallsBackToSudo(t *testing.T) {
	cmd := RetireCommand(&registry.Service{Deploy: &registry.Deploy{Retire: []string{"/etc/example/core.env"}}})
	if want := "rm -rf -- '/etc/example/core.env' 2>/dev/null || sudo -n rm -rf -- '/etc/example/core.env'"; cmd[2] != want {
		t.Errorf("cmd = %q", cmd[2])
	}
}
