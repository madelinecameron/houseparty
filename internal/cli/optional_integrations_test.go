package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

// asCLIEnv makes the test binary run as houseparty: TestMain hands the
// JSON-encoded args in it to Main and exits.
const asCLIEnv = "HOUSEPARTY_TEST_AS_CLI"

func runAsCLI(encoded string) {
	var args []string
	if err := json.Unmarshal([]byte(encoded), &args); err != nil {
		panic(err)
	}
	os.Exit(Main(args))
}

// TestMainCommandsWithoutOptionalIntegrations runs the main commands with no
// Clawband, poppy or workplace-protocols configured. Each must exit 0 and
// make no network call. The child's environment holds nothing but what is set
// here, so CLAWBAND_* and HOUSEPARTY_WORKPLACE_PROTOCOLS are unset, HOME has no
// ~/.dev-config or poppy config, and PATH has no poppy or tailscale. Every
// HTTP(S) request goes to the proxy, which counts it.
func TestMainCommandsWithoutOptionalIntegrations(t *testing.T) {
	var (
		mu   sync.Mutex
		hits []string
	)
	proxy := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		hits = append(hits, r.Method+" "+r.Host)
		mu.Unlock()
		w.WriteHeader(http.StatusBadGateway)
	}))
	t.Cleanup(proxy.Close)

	_, file, _, _ := runtime.Caller(0)
	registry := filepath.Join(filepath.Dir(file), "..", "..", "examples", "registry")

	env := []string{
		"HOME=" + t.TempDir(),
		"HOUSEPARTY_HOME=" + t.TempDir(),
		"PATH=" + t.TempDir(),
		"HOUSEPARTY_NO_COLOR=1",
		"HTTP_PROXY=" + proxy.URL,
		"HTTPS_PROXY=" + proxy.URL,
	}

	mcpInput := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"houseparty_status","arguments":{"project":"acme","env":"prod"}}}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"houseparty_fleet","arguments":{}}}`,
	}, "\n") + "\n"

	cases := []struct {
		args  []string
		stdin string
	}{
		{args: []string{"validate"}},
		{args: []string{"ls"}},
		{args: []string{"status"}},
		{args: []string{"cost"}},
		{args: []string{"provenance"}},
		{args: []string{"history"}},
		{args: []string{"previews"}},
		{args: []string{"deploy", "acme", "dev", "--all", "--dry-run"}},
		{args: []string{"fleet"}},
		{args: []string{"workplace-protocols"}},
		{args: []string{"mcp"}, stdin: mcpInput},
	}
	for _, c := range cases {
		t.Run(strings.Join(c.args, " "), func(t *testing.T) {
			encoded, _ := json.Marshal(append([]string{"--registry", registry}, c.args...))
			cmd := exec.Command(os.Args[0])
			cmd.Env = append(env, asCLIEnv+"="+string(encoded))
			cmd.Stdin = strings.NewReader(c.stdin)
			var out bytes.Buffer
			cmd.Stdout, cmd.Stderr = &out, &out
			if err := cmd.Run(); err != nil {
				t.Fatalf("%v\n%s", err, out.String())
			}
			if strings.Contains(out.String(), `"isError":true`) {
				t.Errorf("an MCP tool call failed:\n%s", out.String())
			}
			for _, word := range []string{"clawband", "error:"} {
				if strings.Contains(strings.ToLower(out.String()), word) {
					t.Errorf("output mentions %q:\n%s", word, out.String())
				}
			}
		})
	}

	mu.Lock()
	defer mu.Unlock()
	if len(hits) > 0 {
		t.Errorf("made network calls: %v", hits)
	}
}

func TestDryRunRejectsWritesBeforeDispatch(t *testing.T) {
	home := t.TempDir()
	root := t.TempDir()
	manifest := filepath.Join(root, "preview.yaml")
	cleanup := filepath.Join(home, "cleanup")
	const preview = `project: acme
env: pr-123
lifecycle:
  kind: preview
  expires_at: "2020-01-01T00:00:00Z"
  auto_reap: true
  reap:
    argv: ["/usr/bin/touch", "CLEANUP"]
services:
  - name: web
    role: app
    provider: render
    connect: render-ssh
`
	data := strings.ReplaceAll(preview, "CLEANUP", cleanup)
	if err := os.WriteFile(manifest, []byte(data), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args []string, wantCode int) {
		t.Helper()
		encoded, _ := json.Marshal(append([]string{"--registry", root}, args...))
		cmd := exec.Command(os.Args[0])
		cmd.Env = []string{asCLIEnv + "=" + string(encoded), "HOME=" + home, "HOUSEPARTY_HOME=" + home, "PATH=" + home, "HOUSEPARTY_NO_COLOR=1"}
		out, err := cmd.CombinedOutput()
		if cmd.ProcessState == nil || cmd.ProcessState.ExitCode() != wantCode || (wantCode != 0 && !bytes.Contains(out, []byte("--dry-run"))) {
			t.Errorf("%q: want exit %d, got %v: %s", args, wantCode, err, out)
		}
	}
	for _, args := range [][]string{
		{"reap", "--expired", "--execute"},
		{"reap", "acme", "pr-123", "--execute"},
		{"config", "init"},
		{"register", "--project", "demo", "--env", "prod", "--service", "app", "--host", "demo", "--provider", "local"},
		{"import", "--apply"},
		{"dev", "auth", "forget", "acme"},
		{"dev", "check", "--run"},
		{"verify", "--sweep"},
		{"verify", "-sweep"},
		{"mcp", "--allow-local-exec"},
	} {
		run(append([]string{"--dry-run"}, args...), 2)
		run(append(args, "--dry-run"), 2)
	}
	run([]string{"reap", "--expired", "--execute", "-dry-run=true"}, 2)
	run([]string{"--dry-run", "reap", "--expired", "--execute", "--dry-run=false"}, 2)
	run([]string{"reap", "--expired", "--dry-run"}, 0)
	if b, err := os.ReadFile(manifest); err != nil || string(b) != data {
		t.Fatalf("preview changed: %v", err)
	}
	for _, dir := range []string{home, root} {
		entries, err := os.ReadDir(dir)
		if err != nil || (dir == home && len(entries) != 0) || (dir == root && len(entries) != 1) {
			t.Fatalf("unexpected changes in %s: %v, %v", dir, entries, err)
		}
	}
}
