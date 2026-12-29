package devkit

import (
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"testing"
)

var placeholder = regexp.MustCompile(`\{\{[A-Z_]+\}\}`)

func TestEveryShapeGeneratesAConformingMakefile(t *testing.T) {
	for _, shape := range Shapes {
		t.Run(string(shape), func(t *testing.T) {
			dir := t.TempDir()
			plan, err := Render(Scaffold{
				Dir: dir, Makefile: true, Shape: shape, Port: 4321, Health: "/status",
				Test: "run-tests", Run: "start-server",
			})
			if err != nil {
				t.Fatal(err)
			}
			if len(plan.Files) != 1 || plan.Files[0].Path != "Makefile" {
				t.Fatalf("planned files: %+v", plan.Files)
			}
			body := plan.Files[0].Content
			if m := placeholder.FindString(body); m != "" {
				t.Errorf("unrendered placeholder %s", m)
			}
			for _, want := range []string{"4321", "/status", "run-tests"} {
				if !strings.Contains(body, want) {
					t.Errorf("Makefile missing %q", want)
				}
			}
			if _, _, err := Write(plan); err != nil {
				t.Fatal(err)
			}
			rep, err := Check(dir)
			if err != nil {
				t.Fatal(err)
			}
			if !rep.Conforms() {
				t.Fatalf("broken Makefile: missing=%v findings=%+v", rep.Missing, rep.Findings)
			}
		})
	}
}

func TestMakefileWithoutATestCommand(t *testing.T) {
	dir := t.TempDir()
	plan, err := Render(Scaffold{Dir: dir, Makefile: true, Shape: ShapeProcess, Port: 8080, Health: "/healthz", Run: "serve"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := Write(plan); err != nil {
		t.Fatal(err)
	}
	rep, err := Check(dir)
	if err != nil || !rep.Conforms() {
		t.Fatalf("smoke-only Makefile: %+v, %v", rep, err)
	}
	if slices.Contains(rep.Targets, "test") || strings.Contains(plan.Files[0].Content, "verify_step,test,") {
		t.Fatal("generated a test target or verify step without a command")
	}
}

func TestRenderRejectsMissingRunCommand(t *testing.T) {
	for _, shape := range []Shape{ShapeProcess, ShapeHybrid} {
		_, err := Render(Scaffold{Makefile: true, Shape: shape, Port: 8080})
		if err == nil || !strings.Contains(err.Error(), "--run") {
			t.Errorf("shape %q reported %v", shape, err)
		}
	}
}

func TestRenderRejectsUnknownShape(t *testing.T) {
	_, err := Render(Scaffold{Makefile: true, Shape: "kubernetes"})
	if err == nil {
		t.Fatal("an unknown shape was accepted")
	}
}

func TestConformanceWorkflowIsOptInAndPinned(t *testing.T) {
	scaffold := Scaffold{Dir: t.TempDir()}
	plan, err := Render(scaffold)
	if err != nil || len(plan.Files) != 0 {
		t.Fatalf("default plan: %+v, %v", plan, err)
	}
	scaffold.CI = true
	plan, err = Render(scaffold)
	if err != nil {
		t.Fatal(err)
	}
	if len(plan.Files) != 1 || plan.Files[0].Path != filepath.Join(".github", "workflows", "dev-contract.yml") {
		t.Fatalf("CI plan: %+v", plan)
	}
	body := plan.Files[0].Content
	pin := regexp.MustCompile(`github.com/madelinecameron/houseparty/cmd/houseparty@[0-9a-f]{40}\b`)
	if !pin.MatchString(body) || !strings.Contains(body, "houseparty dev check --path .") {
		t.Fatalf("CI workflow does not run a pinned public checker:\n%s", body)
	}
}

func TestExistingScaffoldFilesAreKept(t *testing.T) {
	dir := t.TempDir()
	plan, err := Render(Scaffold{Dir: dir, Makefile: true, CI: true, Shape: ShapeCompose, Port: 8080, Health: "/healthz"})
	if err != nil {
		t.Fatal(err)
	}
	for _, file := range plan.Files {
		path := filepath.Join(dir, file.Path)
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte("handwritten"), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	written, kept, err := Write(plan)
	if err != nil || len(written) != 0 || len(kept) != 2 {
		t.Fatalf("written=%v kept=%v error=%v", written, kept, err)
	}
	for _, file := range plan.Files {
		after, err := os.ReadFile(filepath.Join(dir, file.Path))
		if err != nil || string(after) != "handwritten" {
			t.Fatalf("existing %s changed: %s, %v", file.Path, after, err)
		}
	}
}
