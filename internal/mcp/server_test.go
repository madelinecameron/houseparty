package mcp

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/secrets"
)

func testServer(t *testing.T) *Server {
	t.Helper()
	root := t.TempDir()
	dir := filepath.Join(root, "acme")
	os.MkdirAll(dir, 0o755)
	manifest := `project: acme
env: prod
services:
  - name: web
    role: app
    provider: hetzner
    connect: tailscale-ssh
    host: acme-prod-web
  - name: db
    role: postgres
    connect: provider-api
    connection_secret: op://vault/db/url
`
	if err := os.WriteFile(filepath.Join(dir, "prod.yaml"), []byte(manifest), 0o644); err != nil {
		t.Fatal(err)
	}
	return &Server{
		Cfg:      &config.Config{RegistryPath: root},
		Resolver: secrets.Default(),
		Version:  "test",
	}
}

// roundtrip runs a batch of request lines through Serve and returns the decoded
// responses keyed by id.
func roundtrip(t *testing.T, s *Server, lines ...string) map[float64]map[string]any {
	t.Helper()
	in := strings.NewReader(strings.Join(lines, "\n") + "\n")
	var out bytes.Buffer
	if err := s.Serve(in, &out); err != nil {
		t.Fatalf("serve: %v", err)
	}
	res := map[float64]map[string]any{}
	for _, line := range strings.Split(strings.TrimSpace(out.String()), "\n") {
		if line == "" {
			continue
		}
		var m map[string]any
		if err := json.Unmarshal([]byte(line), &m); err != nil {
			t.Fatalf("bad response line %q: %v", line, err)
		}
		if id, ok := m["id"].(float64); ok {
			res[id] = m
		}
	}
	return res
}

func TestInitializeAndToolsList(t *testing.T) {
	s := testServer(t)
	res := roundtrip(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
	)
	if res[1]["result"] == nil {
		t.Fatal("initialize returned no result")
	}
	tools := res[2]["result"].(map[string]any)["tools"].([]any)
	if len(tools) < 6 {
		t.Fatalf("expected >=6 tools, got %d", len(tools))
	}
}

func TestNotificationProducesNoResponse(t *testing.T) {
	s := testServer(t)
	in := strings.NewReader(`{"jsonrpc":"2.0","method":"notifications/initialized"}` + "\n")
	var out bytes.Buffer
	if err := s.Serve(in, &out); err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(out.String()) != "" {
		t.Fatalf("notification should produce no output, got %q", out.String())
	}
}

func TestToolCallFind(t *testing.T) {
	s := testServer(t)
	res := roundtrip(t, s,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"houseparty_find","arguments":{"project":"acme","env":"prod","service":"web"}}}`,
	)
	content := res[5]["result"].(map[string]any)["content"].([]any)
	text := content[0].(map[string]any)["text"].(string)
	var svc map[string]any
	if err := json.Unmarshal([]byte(text), &svc); err != nil {
		t.Fatalf("tool text not JSON: %v", err)
	}
	if svc["host"] != "acme-prod-web" {
		t.Fatalf("host = %v", svc["host"])
	}
}

func TestJoinCommandNeverLeaksSecret(t *testing.T) {
	s := testServer(t)
	res := roundtrip(t, s,
		`{"jsonrpc":"2.0","id":6,"method":"tools/call","params":{"name":"houseparty_join","arguments":{"project":"acme","env":"prod","service":"db"}}}`,
	)
	text := res[6]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "op://vault/db/url") {
		t.Fatalf("expected secret pointer in needs_secret, got %s", text)
	}
	if strings.Contains(text, "<connection-string>") == false {
		t.Fatalf("expected redacted placeholder in command, got %s", text)
	}
}

func TestRegisterViaMCPWritesManifest(t *testing.T) {
	s := testServer(t)
	res := roundtrip(t, s,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"houseparty_register","arguments":{"project":"newp","env":"prod","service":"web","connect":"ssh","host":"newp-web","provider":"vultr"}}}`,
	)
	result := res[7]["result"].(map[string]any)
	if result["isError"] == true {
		t.Fatalf("register errored: %v", result)
	}
	if _, err := os.Stat(filepath.Join(s.Cfg.RegistryPath, "newp", "prod.yaml")); err != nil {
		t.Fatalf("manifest not written: %v", err)
	}
}

func TestUnknownToolIsInBandError(t *testing.T) {
	s := testServer(t)
	res := roundtrip(t, s,
		`{"jsonrpc":"2.0","id":8,"method":"tools/call","params":{"name":"nope","arguments":{}}}`,
	)
	result := res[8]["result"].(map[string]any)
	if result["isError"] != true {
		t.Fatalf("expected isError true, got %v", result)
	}
}

func TestDeployPlanListsAppEnvKeysNotValues(t *testing.T) {
	s := testServer(t)
	t.Setenv("HP_TEST_STRIPE", "canary-stripe")
	manifest := `project: proj
env: prod
services:
  - name: web
    role: app
    connect: ssh
    host: box
    deploy: {method: compose, path: /srv/proj}
    secrets: {STRIPE_KEY: env://HP_TEST_STRIPE}
`
	if err := os.WriteFile(filepath.Join(s.Cfg.RegistryPath, "proj.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	res := roundtrip(t, s,
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"houseparty_deploy","arguments":{"project":"proj","env":"prod"}}}`,
	)
	text := res[9]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	if !strings.Contains(text, "STRIPE_KEY") || !strings.Contains(text, "/srv/proj/app.env") {
		t.Errorf("plan should name app.env and its keys: %s", text)
	}
	if strings.Contains(text, "canary") {
		t.Errorf("plan leaked a secret value: %s", text)
	}
}

func TestDeployPlanListsFilesAndLoginNotPassword(t *testing.T) {
	s := testServer(t)
	t.Setenv("HP_TEST_GHCR", "canary-ghcr")
	dir := filepath.Join(s.Cfg.RegistryPath, "proj")
	if err := os.MkdirAll(dir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "override.yml"), []byte("services: {}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := `project: proj
env: prod
services:
  - name: web
    role: app
    connect: ssh
    host: box
    deploy:
      method: compose
      path: /srv/proj
      registry: {host: ghcr.io, username: bot, password: env://HP_TEST_GHCR}
      files: [{src: override.yml, dest: docker-compose.override.yml}]
`
	if err := os.WriteFile(filepath.Join(dir, "prod.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	res := roundtrip(t, s,
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"houseparty_deploy","arguments":{"project":"proj","env":"prod"}}}`,
	)
	text := res[10]["result"].(map[string]any)["content"].([]any)[0].(map[string]any)["text"].(string)
	for _, want := range []string{`"/srv/proj/docker-compose.override.yml"`, `"size": 13`, `"0644"`, `"host": "ghcr.io"`, `"username": "bot"`} {
		if !strings.Contains(text, want) {
			t.Errorf("plan should contain %s: %s", want, text)
		}
	}
	if strings.Contains(text, "canary") {
		t.Errorf("plan leaked the registry password: %s", text)
	}
}
