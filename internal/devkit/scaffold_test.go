package devkit

import (
	"encoding/json"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"testing"
)

// The scaffolder's placeholders are all {{SHOUTING}}. Matching that shape
// rather than a bare "{{" is deliberate: the CI template has to write GitHub
// Actions expressions like ${{ secrets.HOUSEPARTY_TOKEN }}, and those are not
// leaks.
var placeholder = regexp.MustCompile(`\{\{[A-Z_]+\}\}`)

func writeFile(t *testing.T, dir, name, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(filepath.Join(dir, name)), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

// --- what everything generated has to satisfy ---------------------------------

// The scaffolder's whole justification is that it produces conformant repos.
// If any shape emits a Makefile the checker rejects, it is worse than useless:
// it teaches people the contract is unmeetable.
func TestEveryShapeGeneratesAConformingMakefile(t *testing.T) {
	for _, shape := range Shapes {
		t.Run(string(shape), func(t *testing.T) {
			dir := t.TempDir()
			plan, err := Render(Scaffold{
				Dir: dir, Shape: shape, Port: 3000, Health: "/health",
				Test: "npm test", Run: "npm run dev",
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Write(plan, false); err != nil {
				t.Fatal(err)
			}
			rep, err := Check(dir)
			if err != nil {
				t.Fatal(err)
			}
			if !rep.Conforms() {
				t.Fatalf("shape %s generated a non-conforming Makefile: missing=%v findings=%+v",
					shape, rep.Missing, rep.Findings)
			}
		})
	}
}

func TestNoPlaceholderSurvivesRendering(t *testing.T) {
	// A leaked {{PORT}} would produce a Makefile that runs and lies.
	for _, shape := range Shapes {
		plan, err := Render(Scaffold{Dir: t.TempDir(), Shape: shape, Port: 9999,
			Health: "/healthz", Test: "go test ./...", Run: "go run ."})
		if err != nil {
			t.Fatal(err)
		}
		for _, f := range plan.Files {
			if m := placeholder.FindString(f.Content); m != "" {
				t.Errorf("%s/%s still contains the placeholder %s", shape, filepath.Base(f.Path), m)
			}
		}
	}
}

func TestGeneratedMakefileUsesTheGivenPortAndHealthPath(t *testing.T) {
	plan, _ := Render(Scaffold{Dir: t.TempDir(), Shape: ShapeHybrid, Port: 4321,
		Health: "/status", Test: "t", Run: "r"})
	body := plan.Files[0].Content
	if !strings.Contains(body, "4321") || !strings.Contains(body, "/status") {
		t.Fatalf("port or health path not threaded through:\n%s", body)
	}
}

func TestTheConformanceWorkflowIsGenerated(t *testing.T) {
	plan, _ := Render(Scaffold{Dir: "/x", Shape: ShapeCompose, Test: "t"})
	found := false
	for _, f := range plan.Files {
		if strings.HasSuffix(f.Path, filepath.Join(".github", "workflows", "dev-contract.yml")) {
			found = true
			if !strings.Contains(f.Content, "dev check --path .") {
				t.Error("the workflow does not actually run the checker")
			}
		}
	}
	if !found {
		t.Fatal("no conformance workflow generated — the gate is the point")
	}
}

func TestTheArchitectureHintIsGenerated(t *testing.T) {
	plan, _ := Render(Scaffold{Dir: "/code/thing", Shape: ShapeHybrid, Project: "thing",
		Port: 4321, Health: "/status", Test: "t", Run: "r"})
	var body string
	for _, f := range plan.Files {
		if filepath.Base(f.Path) == "ARCHITECTURE_HINT.md" {
			body = f.Content
		}
	}
	if body == "" {
		t.Fatal("no architecture hint generated")
	}
	// The point of the file is to name choices, not to gesture at having some.
	for _, want := range []string{"thing", "4321", "/status", "Postgres", "Deviations"} {
		if !strings.Contains(body, want) {
			t.Errorf("hint never mentions %q", want)
		}
	}
}

func TestTheArchitectureHintIsNamedWithoutAProject(t *testing.T) {
	// Render is reachable without a registry project, and a header reading
	// "Architecture hint — {{PROJECT}}" would be worse than no header.
	plan, _ := Render(Scaffold{Dir: "/code/thing", Shape: ShapeProcess, Test: "t", Run: "r"})
	for _, f := range plan.Files {
		if filepath.Base(f.Path) == "ARCHITECTURE_HINT.md" &&
			!strings.Contains(f.Content, "Architecture hint — thing") {
			t.Fatalf("hint header did not fall back to the directory name:\n%s",
				strings.SplitN(f.Content, "\n", 2)[0])
		}
	}
}

func TestTheArchitectureHintIsAdviceRatherThanContract(t *testing.T) {
	// `dev check` must not start failing repositories for a missing or edited
	// hint: it is a judgement, and the checker only does facts.
	dir := t.TempDir()
	plan, err := Render(Scaffold{Dir: dir, Shape: ShapeCompose, Test: "t"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Write(plan, false); err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(filepath.Join(dir, "ARCHITECTURE_HINT.md")); err != nil {
		t.Fatal(err)
	}
	rep, err := Check(dir)
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Conforms() {
		t.Fatalf("removing the hint broke conformance: missing=%v findings=%+v",
			rep.Missing, rep.Findings)
	}
}

// --- inference ----------------------------------------------------------------

func TestComposeThatBuildsTheRepoIsTheComposeShape(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "docker-compose.yml", "services:\n  api:\n    build: .\n")
	s, notes := Infer(dir)
	if s.Shape != ShapeCompose {
		t.Fatalf("got %s, want compose (notes: %v)", s.Shape, notes)
	}
}

func TestComposeWithoutABuildIsHybrid(t *testing.T) {
	// planter's case: Postgres, Redis and MinIO in compose, server on the host.
	// Calling this "compose" would generate an `up` that starts the datastores
	// and reports success while nothing is serving.
	dir := t.TempDir()
	writeFile(t, dir, "docker-compose.yml", "services:\n  postgres:\n    image: postgres:16\n")
	s, notes := Infer(dir)
	if s.Shape != ShapeHybrid {
		t.Fatalf("a datastores-only stack inferred as %s, want hybrid (notes: %v)", s.Shape, notes)
	}
}

func TestNoComposeIsAProcess(t *testing.T) {
	s, _ := Infer(t.TempDir())
	if s.Shape != ShapeProcess {
		t.Fatalf("got %s, want process", s.Shape)
	}
}

func TestInferenceReadsPackageJSON(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "package.json", `{"scripts":{"dev":"tsx watch src/index.ts","test":"vitest"}}`)
	s, _ := Infer(dir)
	if s.Run != "npm run dev" || s.Test != "npm test" {
		t.Fatalf("run=%q test=%q", s.Run, s.Test)
	}
}

func TestInferenceReadsGoMod(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "go.mod", "module example.com/x\n")
	s, _ := Infer(dir)
	if s.Test != "go test ./..." {
		t.Fatalf("test=%q", s.Test)
	}
}

func TestEveryInferenceIsReported(t *testing.T) {
	// Guessing is fine; guessing silently is not. A wrong shape is cheap to fix
	// and expensive to not notice.
	dir := t.TempDir()
	writeFile(t, dir, "docker-compose.yml", "services:\n  db:\n    image: postgres\n")
	_, notes := Infer(dir)
	if len(notes) == 0 {
		t.Fatal("inference produced no explanation of what it decided")
	}
	joined := strings.Join(notes, "\n")
	if !strings.Contains(joined, "shape=") {
		t.Fatalf("notes never say which shape was chosen: %v", notes)
	}
}

func TestUnsetCommandsFailLoudlyRatherThanSilently(t *testing.T) {
	// A `test` target that quietly succeeds without running anything is the
	// worst outcome — CI goes green on a project with no tests wired up.
	s, _ := Infer(t.TempDir())
	if !strings.Contains(s.Test, "exit 1") {
		t.Fatalf("uninferred test command does not fail: %q", s.Test)
	}
	if !strings.Contains(s.Run, "exit 1") {
		t.Fatalf("uninferred run command does not fail: %q", s.Run)
	}
}

// --- writing -------------------------------------------------------------------

func TestExistingFilesAreNotClobbered(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "Makefile", "# hand-written, do not lose\n")
	plan, _ := Render(Scaffold{Dir: dir, Shape: ShapeCompose, Test: "t"})
	done, err := Write(plan, false)
	if err != nil {
		t.Fatal(err)
	}
	if len(done.Skipped) == 0 {
		t.Fatal("an existing Makefile was overwritten without --force")
	}
	body, _ := os.ReadFile(filepath.Join(dir, "Makefile"))
	if !strings.Contains(string(body), "hand-written") {
		t.Fatal("the existing Makefile was destroyed")
	}
}

func TestForceOverwrites(t *testing.T) {
	dir := t.TempDir()
	writeFile(t, dir, "Makefile", "# old\n")
	plan, _ := Render(Scaffold{Dir: dir, Shape: ShapeCompose, Test: "t"})
	if _, err := Write(plan, true); err != nil {
		t.Fatal(err)
	}
	body, _ := os.ReadFile(filepath.Join(dir, "Makefile"))
	if strings.Contains(string(body), "# old") {
		t.Fatal("--force did not overwrite")
	}
}

func TestComposeShapesAreWarnedAboutTheHealthcheck(t *testing.T) {
	// The single most common real defect. The scaffolder cannot add the
	// healthcheck itself — it does not know which service runs your code — so
	// the least it can do is say so every time.
	plan, _ := Render(Scaffold{Dir: "/x", Shape: ShapeCompose, Test: "t"})
	if !strings.Contains(strings.Join(plan.Notes, " "), "healthcheck") {
		t.Fatalf("no healthcheck warning for a compose project: %v", plan.Notes)
	}
}

func TestManifestNamesThePathAndHealthEndpoint(t *testing.T) {
	m := Manifest(Scaffold{Dir: "/code/thing", Shape: ShapeCompose, Project: "thing",
		Port: 3000, Health: "/health", Signup: "http://localhost:3000/sign-up"})
	for _, want := range []string{"project: thing", "/code/thing", "port: 3000",
		"http://localhost:3000/health", "sign-up"} {
		if !strings.Contains(m, want) {
			t.Errorf("manifest missing %q:\n%s", want, m)
		}
	}
}

func TestUnknownShapeIsRejected(t *testing.T) {
	if _, err := Render(Scaffold{Dir: "/x", Shape: "kubernetes"}); err == nil {
		t.Fatal("an unknown shape was accepted")
	}
}

// --- the agent-side contract ---------------------------------------------------

// The Stop hook only gates a repository that opted in, so scaffolding the opt-in
// is the whole reason it reaches the fleet at all. A repository that gets a
// Makefile but no verify.json is one where an agent can still finish a turn on
// failing tests.
func TestEveryShapeScaffoldsTheVerifyOptIn(t *testing.T) {
	for _, shape := range Shapes {
		t.Run(string(shape), func(t *testing.T) {
			dir := t.TempDir()
			plan, err := Render(Scaffold{
				Dir: dir, Shape: shape, Port: 3000, Health: "/health",
				Test: "npm test", Run: "npm run dev",
			})
			if err != nil {
				t.Fatal(err)
			}
			if _, err := Write(plan, false); err != nil {
				t.Fatal(err)
			}
			body, err := os.ReadFile(filepath.Join(dir, ".claude", "verify.json"))
			if err != nil {
				t.Fatalf("no verify.json scaffolded: %v", err)
			}
			var got struct {
				Test    string `json:"test"`
				Enabled bool   `json:"enabled"`
			}
			if err := json.Unmarshal(body, &got); err != nil {
				t.Fatalf("verify.json is not valid JSON, so the hook would block on it: %v", err)
			}
			// It must delegate to the Makefile, not carry its own copy of the
			// command — two declarations of how to test a repository drift, and
			// the drift is invisible because both still run.
			if got.Test != "make test" {
				t.Errorf("test = %q, want %q", got.Test, "make test")
			}
			if !got.Enabled {
				t.Error("a repository with a real test command should be gated, not opted out")
			}
		})
	}
}

// A repository with nothing to run must not be gated. The Makefile target is
// written to fail loudly on purpose; turning that into a block on every single
// turn is how the gate gets switched off fleet-wide.
func TestNoInferredTestCommandScaffoldsDisabled(t *testing.T) {
	dir := t.TempDir()
	s, _ := Infer(dir) // empty directory: nothing to infer a test command from
	s.Shape = ShapeProcess
	plan, err := Render(s)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := Write(plan, false); err != nil {
		t.Fatal(err)
	}
	body, err := os.ReadFile(filepath.Join(dir, ".claude", "verify.json"))
	if err != nil {
		t.Fatal(err)
	}
	var got struct {
		Enabled bool `json:"enabled"`
	}
	if err := json.Unmarshal(body, &got); err != nil {
		t.Fatal(err)
	}
	if got.Enabled {
		t.Error("enabled with no test command; every turn in a fresh repo would block")
	}
}

func TestTheArchitectureHintIsInUSEnglish(t *testing.T) {
	// Agents mirror the dialect of what they read first, and this file is read
	// early in every new repo, so a British spelling here spreads fleet-wide.
	plan, _ := Render(Scaffold{Dir: "/code/thing", Shape: ShapeHybrid, Project: "thing",
		Port: 4321, Health: "/status", Test: "t", Run: "r"})
	var body string
	for _, f := range plan.Files {
		if filepath.Base(f.Path) == "ARCHITECTURE_HINT.md" {
			body = f.Content
		}
	}
	if !strings.Contains(body, "US English") {
		t.Error("hint never calls out US English")
	}
	lower := strings.ToLower(body)
	for _, uk := range []string{"colour", "judgement", "modelling", "initialis",
		"normalis", "behaviour", "organis", "catalogue", "containeris"} {
		if strings.Contains(lower, uk) {
			t.Errorf("hint contains British spelling %q", uk)
		}
	}
}
