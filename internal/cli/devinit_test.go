package cli

import (
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/config"
)

func TestDevInitForcePreservesRegistry(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	ctx := &Context{Cfg: &config.Config{RegistryPath: root}, Out: io.Discard, Err: io.Discard}
	args := []string{dir, "--project", "demo", "--run", "serve", "--test", "check", "--register", "--force"}
	ctx.DryRun = true
	if err := devInit(ctx, args); err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{root, dir} {
		if entries, err := os.ReadDir(path); err != nil || len(entries) > 0 {
			t.Fatalf("preview changed %s: %v %v", path, entries, err)
		}
	}
	ctx.DryRun = false
	if err := devInit(ctx, args); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "demo", "dev.yaml")
	b, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	original := "# reviewed config\n" + string(b)
	if err := os.WriteFile(path, []byte(original), 0600); err != nil {
		t.Fatal(err)
	}
	if err := devInit(ctx, args); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("expected manifest collision, got %v", err)
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != original {
		t.Fatalf("existing manifest changed: %v", err)
	}
}

func TestDevRefusesAmbiguousWorkingCopies(t *testing.T) {
	root := t.TempDir()
	for _, env := range []string{"dev", "staging"} {
		data := "project: demo\nenv: " + env + "\ndev: {path: .}\nservices: [{name: app, role: app, connect: ssh, host: demo.example}]\n"
		if err := os.WriteFile(filepath.Join(root, env+".yaml"), []byte(data), 0600); err != nil {
			t.Fatal(err)
		}
	}
	t.Chdir(root)
	ctx := &Context{Cfg: &config.Config{RegistryPath: root}, Out: io.Discard, Err: io.Discard, DryRun: true}
	if _, err := ctx.actionRegistry(); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{"up", "demo"}, {"down"}, {"test", "demo", "extra"}} {
		if err := runDev(ctx, args); err == nil {
			t.Errorf("accepted ambiguous target %q", args)
		}
	}
}
