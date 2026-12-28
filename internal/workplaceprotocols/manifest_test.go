package workplaceprotocols

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

const sample = `
tailnet: tailnet.example.net
services:
  - name: registry
    url: ssh://operator@registry-box.tailnet.example.net/srv/registry.git
    parameters:
      checkout: ~/registry
toolchain:
  tools:
    - name: poppy
      version: v1.4.2
      role: agent
    - name: houseparty
      version: v0.9.0
    - name: dashboard
      version: v0.5.0
      where: [tag:infra]
`

func writeTemp(t *testing.T, name, body string) string {
	t.Helper()
	dir := t.TempDir()
	p := filepath.Join(dir, name)
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLoad(t *testing.T) {
	manifest, err := Load(writeTemp(t, "workplace-protocols.yaml", sample))
	if err != nil {
		t.Fatal(err)
	}
	if manifest.Discovery.Tailnet != "tailnet.example.net" {
		t.Errorf("tailnet = %q", manifest.Discovery.Tailnet)
	}
	if registry, ok := manifest.Discovery.Service("registry"); !ok || registry.Parameters["checkout"] != "~/registry" {
		t.Errorf("registry = %+v, %v", registry, ok)
	}
	if manifest.Toolchain.Channel != "stable" {
		t.Errorf("channel default = %q, want stable", manifest.Toolchain.Channel)
	}
	if len(manifest.Toolchain.Tools) != 3 {
		t.Fatalf("tools = %d, want 3", len(manifest.Toolchain.Tools))
	}
	ops := manifest.Toolchain.Tools[2]
	if ops.Name != "dashboard" || len(ops.Where) != 1 || ops.Where[0] != "tag:infra" {
		t.Errorf("dashboard tool = %+v", ops)
	}
}

func TestLoadMissingIsTyped(t *testing.T) {
	_, err := Load(filepath.Join(t.TempDir(), "nope.yaml"))
	if !IsNotFound(err) {
		t.Fatalf("err = %v, want NotFoundError", err)
	}
}

func TestLoadValidatesSharedCatalog(t *testing.T) {
	invalid := strings.Replace(sample, "version: v1.4.2", "version: ''", 1)
	_, err := Load(writeTemp(t, "workplace-protocols.yaml", invalid))
	if err == nil || !strings.Contains(err.Error(), "version required") {
		t.Fatalf("err = %v, want shared catalog validation", err)
	}
}

func TestDefaultPathPrefersRegistryAdjacent(t *testing.T) {
	reg := t.TempDir()
	adj := filepath.Join(filepath.Dir(reg), "workplace-protocols.yaml")
	if err := os.WriteFile(adj, []byte("tailnet: x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	defer os.Remove(adj)
	if got := DefaultPath(reg, "/cfg"); got != adj {
		t.Errorf("DefaultPath = %q, want %q", got, adj)
	}
}

func TestDefaultPathFallsBackToConfigDir(t *testing.T) {
	// HOME is pinned to an empty directory: the shared-config lookup below sits
	// between the registry and the config dir, and without this the result
	// depends on whether the machine running the tests happens to have a
	// contract vendored in its real home.
	t.Setenv("HOME", t.TempDir())

	reg := t.TempDir() // no adjacent or inner workplace-protocols.yaml
	want := filepath.Join("/cfg", "workplace-protocols.yaml")
	if got := DefaultPath(reg, "/cfg"); got != want {
		t.Errorf("DefaultPath = %q, want %q", got, want)
	}
}

// The fleet vendors the contract into ~/.dev-config alongside toolbox.toml, so
// a machine finds it without being configured. It ranks below the registry,
// which stays authoritative where one is checked out.
func TestDefaultPathFindsSharedConfig(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)

	shared := filepath.Join(home, ".dev-config")
	if err := os.MkdirAll(shared, 0o755); err != nil {
		t.Fatal(err)
	}
	vendored := filepath.Join(shared, "workplace-protocols.yaml")
	if err := os.WriteFile(vendored, []byte("tailnet: tailnet.example.net\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	if got := DefaultPath(t.TempDir(), "/cfg"); got != vendored {
		t.Errorf("DefaultPath = %q, want the vendored contract at %q", got, vendored)
	}

	// A registry that has one still wins: a machine with a checked-out registry
	// is working against that copy deliberately.
	reg := t.TempDir()
	inReg := filepath.Join(reg, "workplace-protocols.yaml")
	if err := os.WriteFile(inReg, []byte("tailnet: tailnet.example.net\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := DefaultPath(reg, "/cfg"); got != inReg {
		t.Errorf("DefaultPath = %q, want the registry copy at %q", got, inReg)
	}
}
