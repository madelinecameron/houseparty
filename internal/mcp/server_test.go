package mcp

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/config"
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
		Cfg:     &config.Config{RegistryPath: root},
		Version: "test",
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
	s.Cfg.RegistryPath = filepath.Join(t.TempDir(), "registry")
	s.Permissions.RegistryWrites = true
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
		`{"jsonrpc":"2.0","id":9,"method":"tools/call","params":{"name":"houseparty_deploy","arguments":{"project":"proj","env":"prod","service":"web"}}}`,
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
		`{"jsonrpc":"2.0","id":10,"method":"tools/call","params":{"name":"houseparty_deploy","arguments":{"project":"proj","env":"prod","service":"web"}}}`,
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

func TestCatalogOmitsRawManifestValues(t *testing.T) {
	s := testServer(t)
	manifest := filepath.Join(s.Cfg.RegistryPath, "acme", "prod.yaml")
	data := `project: acme
env: prod
meta:
  note: fixture-env-note
services:
  - name: web
    role: app
    connect: ssh
    host: example.invalid
    env:
      EXAMPLE: fixture-env-value
    secrets:
      EXAMPLE_TOKEN: env://MCP_FIXTURE_TOKEN
    meta:
      note: fixture-service-note
`
	if err := os.WriteFile(manifest, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MCP_FIXTURE_TOKEN", "fixture-token-value")

	res := roundtrip(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"houseparty_ls","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"houseparty_find","arguments":{"project":"acme","env":"prod"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"houseparty_find","arguments":{"project":"acme","env":"prod","service":"web"}}}`,
	)
	for id, response := range res {
		result := response["result"].(map[string]any)
		body := result["content"].([]any)[0].(map[string]any)["text"].(string)
		if result["isError"] != false || !strings.Contains(body, "example.invalid") {
			t.Errorf("call %v did not return the expected host: %v", id, result)
		}
		for _, field := range []string{"fixture-", "MCP_FIXTURE_TOKEN", "EXAMPLE_TOKEN"} {
			if strings.Contains(body, field) {
				t.Errorf("call %v exposed registry field %q: %s", id, field, body)
			}
		}
	}
}

func TestProvenancePlanOmitsRepositoryURLCredentials(t *testing.T) {
	s := testServer(t)
	manifest := filepath.Join(s.Cfg.RegistryPath, "acme", "prod.yaml")
	data := `project: acme
env: prod
services:
  - name: web
    role: app
    connect: ssh
    host: example.invalid
    source:
      repo: https://fixture-user@example.invalid/acme/web.git?token=fixture-query
      revision_from: file
      revision_path: /var/www/acme/REVISION
`
	if err := os.WriteFile(manifest, []byte(data), 0o644); err != nil {
		t.Fatal(err)
	}
	res := roundtrip(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"houseparty_provenance","arguments":{"project":"acme","env":"prod","service":"web"}}}`,
	)
	result := res[1]["result"].(map[string]any)
	body := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if result["isError"] != false || !strings.Contains(body, "https://example.invalid/acme/web.git") || strings.Contains(body, "fixture-") {
		t.Fatalf("expected a repository URL without credentials, got %v", result)
	}
}

func TestInvalidRegistryBlocksMCPPlansAndWrites(t *testing.T) {
	s := testServer(t)
	s.Permissions.RegistryWrites = true
	dir := filepath.Join(s.Cfg.RegistryPath, "acme")
	data, err := os.ReadFile(filepath.Join(dir, "prod.yaml"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "duplicate.yaml"), data, 0o644); err != nil {
		t.Fatal(err)
	}

	res := roundtrip(t, s,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"houseparty_join","arguments":{"project":"acme","env":"prod","service":"web"}}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"houseparty_register","arguments":{"project":"newp","env":"prod","service":"web","connect":"ssh","host":"newp-web","provider":"vultr"}}}`,
	)
	for id, response := range res {
		result := response["result"].(map[string]any)
		body := result["content"].([]any)[0].(map[string]any)["text"].(string)
		if result["isError"] != true || !strings.Contains(body, "houseparty validate") {
			t.Errorf("call %v did not fail closed with validation guidance: %v", id, result)
		}
	}
	if _, err := os.Stat(filepath.Join(s.Cfg.RegistryPath, "newp", "prod.yaml")); !os.IsNotExist(err) {
		t.Fatalf("expected no manifest on invalid registry, got %v", err)
	}
}

func TestActionPlansRequireExactEligibleTargets(t *testing.T) {
	s := testServer(t)
	const fixture = `project: globex
env: prod
services:
  - {name: api, role: app, connect: ssh, host: globex-api, deploy: {method: compose, path: /srv/api}}
  - {name: worker, role: worker, connect: ssh, host: globex-worker, deploy: {method: compose, path: /srv/worker}}
`
	path := filepath.Join(s.Cfg.RegistryPath, "globex.yaml")
	if err := os.WriteFile(path, []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name     string
		tool     string
		args     string
		want     string
		rejected bool
	}{
		{"join primary", "join", `{}`, `"service": "api"`, false},
		{"join empty", "join", `{"service":""}`, "nonempty", true},
		{"join fuzzy", "join", `{"service":"ai"}`, "no exact match", true},
		{"join unknown option", "join", `{"servce":"worker"}`, "unknown field", true},
		{"deploy named", "deploy", `{"service":"api"}`, `"backend": "compose"`, false},
		{"deploy bulk", "deploy", `{"all":true}`, `"service": "worker"`, false},
		{"deploy omitted", "deploy", `{}`, "provide a service name or set all=true", true},
		{"deploy with empty service and bulk", "deploy", `{"service":"","all":true}`, "nonempty", true},
		{"deploy with null service and bulk", "deploy", `{"service":null,"all":true}`, "nonempty", true},
		{"deploy mixed scopes", "deploy", `{"service":"worker","all":true}`, "cannot be combined", true},
		{"deploy fuzzy", "deploy", `{"service":"wrkr"}`, "no exact match", true},
		{"deploy unknown option", "deploy", `{"service":"api","al":true}`, "unknown field", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			args := map[string]any{"project": "globex", "env": "prod"}
			if err := json.Unmarshal([]byte(tc.args), &args); err != nil {
				t.Fatal(err)
			}
			raw, err := json.Marshal(args)
			if err != nil {
				t.Fatal(err)
			}
			req := fmt.Sprintf(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"houseparty_%s","arguments":%s}}`, tc.tool, raw)
			result := roundtrip(t, s, req)[1]["result"].(map[string]any)
			out := result["content"].([]any)[0].(map[string]any)["text"].(string)
			if result["isError"] != tc.rejected || !strings.Contains(out, tc.want) {
				t.Fatalf("want rejected=%v and %q, got %v", tc.rejected, tc.want, result)
			}
		})
	}

	inactive := strings.Replace(fixture, "role: worker,", "role: worker, status: suspended, status_reason: maintenance,", 1)
	if err := os.WriteFile(path, []byte(inactive), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"join", "deploy"} {
		if _, err := s.dispatch("houseparty_"+tool, json.RawMessage(`{"project":"globex","env":"prod","service":"worker"}`)); err == nil || !strings.Contains(err.Error(), "is suspended") {
			t.Errorf("%s accepted a suspended service: %v", tool, err)
		}
	}
	if _, err := s.dispatch("houseparty_deploy", json.RawMessage(`{"project":"globex","env":"prod","all":true}`)); err == nil || !strings.Contains(err.Error(), "globex/prod/worker is suspended") {
		t.Errorf("bulk deploy accepted a suspended service: %v", err)
	}

	ambiguous := strings.Replace(fixture, "role: worker,", "role: app,", 1)
	if err := os.WriteFile(path, []byte(ambiguous), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := s.dispatch("houseparty_join", json.RawMessage(`{"project":"globex","env":"prod"}`)); err == nil || !strings.Contains(err.Error(), "more than one primary") {
		t.Errorf("join accepted an ambiguous primary: %v", err)
	}

	if err := os.WriteFile(filepath.Join(s.Cfg.RegistryPath, "duplicate.yaml"), []byte(fixture), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []string{"join", "deploy"} {
		if _, err := s.dispatch("houseparty_"+tool, json.RawMessage(`{"project":"globex","env":"prod","service":"api"}`)); err == nil || !strings.Contains(err.Error(), "houseparty validate") {
			t.Errorf("%s accepted duplicate manifests: %v", tool, err)
		}
	}
}

func TestPlansKeepManifestCommandsPrivate(t *testing.T) {
	s := testServer(t)
	manifest := `project: demo
env: preview
lifecycle:
  kind: preview
  expires_at: "2020-01-01T00:00:00Z"
  auto_reap: true
  reap:
    argv: [delete-preview, fixture-private-argument]
    dir: fixture-private-directory
services:
  - name: app
    role: app
    connect: ssh
    host: demo.example
    deploy:
      method: script
      command: release fixture-private-command
  - name: files
    role: app
    connect: ssh
    host: demo.example
    deploy: {method: files, checkout: /tmp/demo, path: /srv/demo, after: restart fixture-private-hook}
  - name: api
    role: app
    connect: ssh
    host: demo.example
    deploy: {method: compose, path: /srv/api, service: app, migrate: fixture-private-migration}
`
	if err := os.WriteFile(filepath.Join(s.Cfg.RegistryPath, "preview.yaml"), []byte(manifest), 0600); err != nil {
		t.Fatal(err)
	}
	for name, args := range map[string]string{
		"deploy":   `{"project":"demo","env":"preview","all":true}`,
		"reap":     `{"expired":true}`,
		"previews": `{}`,
	} {
		got, err := s.dispatch("houseparty_"+name, json.RawMessage(args))
		if err != nil || !strings.Contains(got, "demo") || strings.Contains(got, "fixture-private") {
			t.Errorf("%s exposed a command or failed: %v %s", name, err, got)
		}
	}
}

func TestDevRunRequiresExplicitProjectAndVerb(t *testing.T) {
	s := testServer(t)
	s.Permissions.LocalExec = true
	for _, raw := range []string{`{"verb":"up"}`, `{"project":"acme","verb":"verify"}`, `{"project":"acme","verb":"up","extra":true}`} {
		if _, err := s.dispatch("houseparty_dev_run", json.RawMessage(raw)); err == nil || (!strings.Contains(err.Error(), "exact project") && !strings.Contains(err.Error(), "unknown field")) {
			t.Errorf("%s reached project lookup: %v", raw, err)
		}
	}
}
