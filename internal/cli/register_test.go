package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/registry"
)

func registrationContext(t *testing.T) (*Context, string, string) {
	t.Helper()
	root := t.TempDir()
	path := filepath.Join(root, "acme", "prod.yaml")
	if err := os.Mkdir(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	manifest := `project: acme
env: prod
services:
  # Existing production API
  - name: api
    role: app
    connect: ssh
    host: api-fixture
    deploy: {method: compose, path: /srv/acme, service: api}
`
	if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	return &Context{Cfg: &config.Config{RegistryPath: root}, Out: &bytes.Buffer{}, Err: &bytes.Buffer{}}, path, manifest
}

func TestRegisterCLIOnlyAddsNewServices(t *testing.T) {
	ctx, path, before := registrationContext(t)
	args := []string{"--project", "acme", "--env", "prod", "--host", "new-fixture", "--connect", "ssh", "--service"}
	if err := runRegister(ctx, append(args, "api")); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("duplicate registration returned %v", err)
	}
	if err := runRegister(ctx, append(args, "api", "--force")); err == nil {
		t.Fatal("register accepted --force")
	}
	if got, err := os.ReadFile(path); err != nil || string(got) != before {
		t.Fatalf("existing manifest changed: %v", err)
	}
	if err := runRegister(ctx, append(args, "worker")); err != nil {
		t.Fatal(err)
	}
	if got, err := os.ReadFile(path); err != nil || !bytes.Contains(got, []byte("name: worker")) || !bytes.Contains(got, []byte("# Existing production API")) {
		t.Fatalf("new service or existing comment is missing: %v", err)
	}
}

func TestImportApplyOnlyAddsNewServices(t *testing.T) {
	ctx, path, _ := registrationContext(t)
	dest := importEnvKey{"acme", "prod"}
	byEnv := map[importEnvKey][]*registry.Service{
		dest: {
			{Name: "api", Role: registry.RoleApp, Connect: registry.ConnectSSH, Host: "new-fixture"},
			{Name: "worker", Role: registry.RoleWorker, Connect: registry.ConnectSSH, Host: "worker-fixture"},
		},
	}
	written, err := writeManifests(ctx, []importEnvKey{dest}, byEnv)
	if err != nil {
		t.Fatal(err)
	}
	if !written["acme/prod/worker"] || written["acme/prod/api"] {
		t.Fatalf("written services = %v", written)
	}
	got, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"host: api-fixture", "# Existing production API", "deploy: ", "host: worker-fixture"} {
		if !bytes.Contains(got, []byte(want)) {
			t.Errorf("manifest lost %q", want)
		}
	}
}
