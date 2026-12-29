package cli

import (
	"bytes"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/registry"
)

func TestDevInitRegistrationPreservesRegistry(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	ctx := &Context{Cfg: &config.Config{RegistryPath: root}, Out: io.Discard, Err: io.Discard}
	args := []string{dir, "--project", "demo", "--register", "--makefile", "--run", "serve"}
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
	reg, err := registry.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	if len(reg.Envs) != 1 || reg.Envs[0].Dev == nil || reg.Envs[0].Dev.Path != dir || len(reg.Envs[0].Services) != 0 {
		t.Fatalf("unexpected registration: %s", b)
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

func TestDevInitChecksExistingMakefileWithoutWriting(t *testing.T) {
	root, dir := t.TempDir(), t.TempDir()
	var out bytes.Buffer
	ctx := &Context{Cfg: &config.Config{RegistryPath: root}, Out: &out, Err: io.Discard}
	path := filepath.Join(dir, "GNUmakefile")
	contents := "up:\ndown:\nlogs:\nstatus:\nurl:\nverify:\nverify-full:\nhelp:\n"
	if err := os.WriteFile(path, []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, args := range [][]string{{dir}, {dir, "--makefile"}} {
		if err := devInit(ctx, args); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(out.String(), "Makefile conforms") {
		t.Fatalf("Makefile check omitted: %s", out.String())
	}
	if after, err := os.ReadFile(path); err != nil || string(after) != contents {
		t.Fatalf("existing Makefile changed: %v", err)
	}
	for path, want := range map[string]int{dir: 1, root: 0} {
		if entries, err := os.ReadDir(path); err != nil || len(entries) != want {
			t.Fatalf("init wrote to %s: %v, %v", path, entries, err)
		}
	}
}

func TestDevInitNeedsRunCommandWithoutATerminal(t *testing.T) {
	dir := t.TempDir()
	var stderr bytes.Buffer
	ctx := &Context{In: strings.NewReader("ignored\n"), Out: io.Discard, Err: &stderr}
	if err := devInit(ctx, []string{dir}); err != nil {
		t.Fatal(err)
	}
	err := devInit(ctx, []string{dir, "--makefile", "--ci"})
	if err == nil || !strings.Contains(err.Error(), "--run") || stderr.Len() > 0 {
		t.Fatalf("got error %v and stderr %q", err, stderr.String())
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) > 0 {
		t.Fatalf("init wrote files: %v, %v", entries, err)
	}
}

func TestDevInitRejectsRemovedOptions(t *testing.T) {
	ctx := &Context{Out: io.Discard, Err: io.Discard}
	for _, args := range [][]string{{"--force"}, {"--signup", "example.test"}} {
		if err := devInit(ctx, args); err == nil {
			t.Errorf("accepted %v", args)
		}
	}
	if err := runDev(ctx, []string{"auth", "list"}); err == nil {
		t.Error("dev auth still runs")
	}
}

func TestDevInitRejectsUnusableOptions(t *testing.T) {
	dir := t.TempDir()
	ctx := &Context{Out: io.Discard, Err: io.Discard}
	for _, args := range [][]string{{dir, "--run", "serve"}, {dir, "--test", "check"}, {dir, "--ci"}} {
		if err := devInit(ctx, args); err == nil || !strings.Contains(err.Error(), "--makefile") {
			t.Errorf("%v returned %v", args, err)
		}
	}
	if entries, err := os.ReadDir(dir); err != nil || len(entries) != 0 {
		t.Fatalf("init wrote files: %v, %v", entries, err)
	}
}
