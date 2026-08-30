package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/madelinecameron/houseparty/internal/config"
)

func TestReapPlansExpiredAutoPreview(t *testing.T) {
	root := t.TempDir()
	manifest := `project: acme
env: pr-123
lifecycle:
  kind: preview
  expires_at: "2026-08-29T11:00:00Z"
  auto_reap: true
  reap:
    argv: [render, services, delete, srv-123]
services:
  - name: web
    role: app
    provider: render
    connect: render-ssh
`
	if err := os.WriteFile(filepath.Join(root, "preview.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	ctx := &Context{
		Cfg: &config.Config{RegistryPath: root}, Out: &out, Err: &out,
		Now: func() time.Time { return time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC) },
	}
	if err := runReap(ctx, []string{"--expired"}); err != nil {
		t.Fatal(err)
	}
	if got := out.String(); !strings.Contains(got, "acme/pr-123 render services delete srv-123") {
		t.Fatalf("output = %q", got)
	}
}

func TestReapRefusesActivePreview(t *testing.T) {
	root := t.TempDir()
	manifest := `project: acme
env: pr-123
lifecycle:
  kind: preview
  expires_at: "2026-08-30T11:00:00Z"
  reap:
    argv: [render, services, delete, srv-123]
services:
  - name: web
    role: app
    provider: render
    connect: render-ssh
`
	if err := os.WriteFile(filepath.Join(root, "preview.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := &Context{
		Cfg: &config.Config{RegistryPath: root}, Out: &bytes.Buffer{}, Err: &bytes.Buffer{},
		Now: func() time.Time { return time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC) },
	}
	err := runReap(ctx, []string{"acme", "pr-123"})
	if err == nil || !strings.Contains(err.Error(), "not an expired preview") {
		t.Fatalf("error = %v", err)
	}
}

func TestReapExecuteRemovesManifestAfterCommand(t *testing.T) {
	root := t.TempDir()
	path := filepath.Join(root, "preview.yaml")
	manifest := `project: acme
env: pr-123
lifecycle:
  kind: preview
  expires_at: "2026-08-29T11:00:00Z"
  reap:
    argv: ["/usr/bin/true"]
services:
  - name: web
    role: app
    provider: render
    connect: render-ssh
`
	if err := os.WriteFile(path, []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	ctx := &Context{
		Cfg: &config.Config{RegistryPath: root}, Out: &bytes.Buffer{}, Err: &bytes.Buffer{},
		Now: func() time.Time { return time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC) },
	}
	if err := runReap(ctx, []string{"acme", "pr-123", "--execute"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("manifest still exists: %v", err)
	}
}
