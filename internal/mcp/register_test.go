package mcp

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestRegisterViaMCPCannotReplaceService(t *testing.T) {
	s := testServer(t)
	s.Permissions.RegistryWrites = true
	path := filepath.Join(s.Cfg.RegistryPath, "acme", "prod.yaml")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	res := roundtrip(t, s,
		`{"jsonrpc":"2.0","id":7,"method":"tools/call","params":{"name":"houseparty_register","arguments":{"project":"acme","env":"prod","service":"web","connect":"ssh","host":"other-fixture"}}}`,
	)
	result := res[7]["result"].(map[string]any)
	text := result["content"].([]any)[0].(map[string]any)["text"].(string)
	if result["isError"] != true || !strings.Contains(text, "already exists") {
		t.Fatalf("duplicate registration returned %v", result)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(before, after) {
		t.Fatalf("duplicate registration changed manifest: %v", err)
	}
}
