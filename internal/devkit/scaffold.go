package devkit

import (
	"embed"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

//go:embed templates/*.mk templates/conformance.yml templates/architecture-hint.md
var templates embed.FS

// Shape is how a project starts. This — not the language — is the axis that
// decides what the contract's implementation looks like.
//
// That is an empirical claim, not a preference. Retrofitting this fleet
// produced one compose template shared unchanged by five repositories across
// TypeScript, Go and Python: the Makefile for a Go API in compose and a
// TypeScript API in compose differ only in the port. Keying templates on
// language would have produced a matrix of six languages by four project types
// that nobody would maintain, to express three genuinely different behaviours.
type Shape string

const (
	// ShapeCompose is everything in containers. `compose up --wait` provides
	// readiness, so the Makefile is a thin wrapper and nothing else is needed.
	ShapeCompose Shape = "compose"

	// ShapeProcess is a binary or script with no containers — the readiness
	// wait has to be written by hand.
	ShapeProcess Shape = "process"

	// ShapeHybrid is datastores in compose with the server on the host, which
	// is what you want when hot reload through a bind mount is worse than hot
	// reload natively. Both halves start; only the server decides readiness.
	ShapeHybrid Shape = "hybrid"
)

// Shapes is every shape, for help text and validation.
var Shapes = []Shape{ShapeCompose, ShapeProcess, ShapeHybrid}

// Scaffold describes what to generate.
//
// Deliberately small. This generates the *contract* — the Makefile, the CI
// gate, the registry entry — plus the stack hint, and never application code.
// A template that
// scaffolds a server with a router, an ORM and a logging setup is wrong within
// months and then goes on generating stale code that gets copied forward; an
// agent writes a better and more current one in seconds. What an agent cannot
// infer is the conventions, and those are exactly what is here.
type Scaffold struct {
	Dir     string
	Shape   Shape
	Port    int
	Health  string // health path, e.g. /healthz
	Test    string // the test command
	Run     string // how the server starts, for process and hybrid
	Project string // registry project name; empty means do not write a manifest
	Signup  string // where an agent registers, if the project has accounts
	Force   bool
}

// Plan is what a scaffold would write, so it can be shown before it is done.
type Plan struct {
	Files   []PlannedFile `json:"files"`
	Skipped []string      `json:"skipped,omitempty"`
	Notes   []string      `json:"notes,omitempty"`
}

type PlannedFile struct {
	Path    string `json:"path"`
	Bytes   int    `json:"bytes"`
	Content string `json:"-"`
}

// Infer guesses the shape and the obvious parameters from what is already in a
// directory, so the common case needs no flags.
//
// It guesses and says so; it never silently decides. A wrong shape is cheap to
// correct and expensive to not notice, so everything inferred is reported in
// the plan's notes.
func Infer(dir string) (Scaffold, []string) {
	s := Scaffold{Dir: dir, Port: 8080, Health: "/healthz"}
	var notes []string

	hasCompose := false
	for _, name := range []string{"docker-compose.yml", "docker-compose.yaml", "compose.yml", "compose.yaml"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			hasCompose = true
			break
		}
	}

	// A compose file that declares no service building this repository is a
	// datastores-only stack, which is the hybrid case rather than the compose
	// one. Checked by looking for a `build:` key, since a stack of stock images
	// is by definition not running your code.
	buildsSomething := false
	if hasCompose {
		for _, name := range []string{"docker-compose.yml", "docker-compose.yaml", "compose.yml", "compose.yaml"} {
			if b, err := os.ReadFile(filepath.Join(dir, name)); err == nil {
				if strings.Contains(string(b), "build:") {
					buildsSomething = true
				}
				break
			}
		}
	}

	switch {
	case hasCompose && buildsSomething:
		s.Shape = ShapeCompose
		notes = append(notes, "found a compose file that builds this repository → shape=compose")
	case hasCompose:
		s.Shape = ShapeHybrid
		notes = append(notes, "found a compose file with no build: → datastores only, so shape=hybrid "+
			"(the server runs on the host)")
	default:
		s.Shape = ShapeProcess
		notes = append(notes, "no compose file → shape=process")
	}

	if pkg, err := os.ReadFile(filepath.Join(dir, "package.json")); err == nil {
		var p struct {
			Scripts map[string]string `json:"scripts"`
		}
		if json.Unmarshal(pkg, &p) == nil {
			if _, ok := p.Scripts["dev"]; ok {
				s.Run = "npm run dev"
				notes = append(notes, "package.json has a dev script → run=npm run dev")
			}
			if _, ok := p.Scripts["test"]; ok {
				s.Test = "npm test"
			}
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "go.mod")); err == nil {
		if s.Run == "" {
			s.Run = "go run ./cmd/..."
			notes = append(notes, "go.mod present → run=go run ./cmd/... (check the path)")
		}
		if s.Test == "" {
			s.Test = "go test ./..."
		}
	}
	if _, err := os.Stat(filepath.Join(dir, "pyproject.toml")); err == nil {
		if s.Test == "" {
			s.Test = "uv run pytest"
			notes = append(notes, "pyproject.toml present → test=uv run pytest")
		}
	}

	if s.Test == "" {
		s.Test = `@echo "no test command set — edit the Makefile" && exit 1`
		notes = append(notes, "could not infer a test command; the target fails loudly until you set one")
	}
	if s.Run == "" && s.Shape != ShapeCompose {
		s.Run = `@echo "no run command set — edit the Makefile" && exit 1`
		notes = append(notes, "could not infer how the server starts; up will fail until you set it")
	}
	return s, notes
}

// Render produces the files a scaffold would write, without touching disk.
func Render(s Scaffold) (Plan, error) {
	var plan Plan

	if s.Shape == "" {
		return plan, fmt.Errorf("no shape; want one of %v", Shapes)
	}
	valid := false
	for _, sh := range Shapes {
		if sh == s.Shape {
			valid = true
		}
	}
	if !valid {
		return plan, fmt.Errorf("unknown shape %q; want one of %v", s.Shape, Shapes)
	}
	if s.Port == 0 {
		s.Port = 8080
	}
	if s.Health == "" {
		s.Health = "/healthz"
	}

	raw, err := templates.ReadFile("templates/" + string(s.Shape) + ".mk")
	if err != nil {
		return plan, err
	}
	verifyMk, err := templates.ReadFile("templates/verify.mk")
	if err != nil {
		return plan, err
	}
	raw = append(raw, verifyMk...)
	body := strings.NewReplacer(
		"{{PORT}}", fmt.Sprint(s.Port),
		"{{HEALTH_PATH}}", s.Health,
		"{{TEST_COMMAND}}", s.Test,
		"{{RUN_COMMAND}}", s.Run,
	).Replace(string(raw))

	plan.Files = append(plan.Files, PlannedFile{
		Path: filepath.Join(s.Dir, "Makefile"), Bytes: len(body), Content: body,
	})

	wf, err := templates.ReadFile("templates/conformance.yml")
	if err != nil {
		return plan, err
	}
	plan.Files = append(plan.Files, PlannedFile{
		Path:  filepath.Join(s.Dir, ".github", "workflows", "dev-contract.yml"),
		Bytes: len(wf), Content: string(wf),
	})

	// The stack hint is the other half of what an agent cannot infer. The
	// Makefile says how to run this repository; this says what to build it out
	// of, which is the question every new repository re-answers from scratch
	// and answers differently. Unlike the Makefile it is advice, not contract —
	// `dev check` never reads it — but writing it at init is what makes the
	// default cheaper than the alternative, which is the only thing that makes
	// a default hold.
	hint, err := templates.ReadFile("templates/architecture-hint.md")
	if err != nil {
		return plan, err
	}
	name := s.Project
	if name == "" {
		name = filepath.Base(s.Dir)
	}
	hintBody := strings.NewReplacer(
		"{{PROJECT}}", name,
		"{{PORT}}", fmt.Sprint(s.Port),
		"{{HEALTH_PATH}}", s.Health,
	).Replace(string(hint))
	plan.Files = append(plan.Files, PlannedFile{
		Path:  filepath.Join(s.Dir, "ARCHITECTURE_HINT.md"),
		Bytes: len(hintBody), Content: hintBody,
	})

	// The agent-side half of the same contract. Claude Code's Stop hook refuses
	// to end a turn that changed source files unless a command it runs itself
	// exits zero; this file is how a repository opts in and names that command.
	//
	// It points at `make test` rather than repeating s.Test, deliberately. The
	// Makefile is already the single place this fleet declares how a repository
	// is tested — duplicating the command here would create a second one to
	// drift, and the drift would be silent because both sides "work".
	//
	// Disabled when no test command could be inferred. The Makefile target is
	// written to fail loudly in that case, which is right for a human running it
	// on purpose and wrong for a gate that fires on every turn: a repository that
	// blocks constantly before it has any tests teaches you to switch the gate
	// off, and a gate you switched off protects nothing.
	verify := map[string]any{
		"test":       "make test",
		"timeout_ms": 120000,
		"enabled":    !strings.Contains(s.Test, "no test command set"),
		"ignore":     []string{"*.md", "docs/", ".claude/", ".github/"},
	}
	verifyBody, err := json.MarshalIndent(verify, "", "  ")
	if err != nil {
		return plan, err
	}
	verifyBody = append(verifyBody, '\n')
	plan.Files = append(plan.Files, PlannedFile{
		Path:  filepath.Join(s.Dir, ".claude", "verify.json"),
		Bytes: len(verifyBody), Content: string(verifyBody),
	})
	if !verify["enabled"].(bool) {
		plan.Notes = append(plan.Notes,
			"no test command was inferred, so .claude/verify.json is written disabled — "+
				"set the Makefile's test target, then flip enabled to true")
	}

	plan.Notes = append(plan.Notes,
		"`make verify` writes its summary and logs to `.verify/` — gitignore it")
	if s.Shape != ShapeCompose {
		plan.Notes = append(plan.Notes,
			"this shape backgrounds a process, so `.dev/` holds the pidfile and log — gitignore it")
	}
	if s.Shape != ShapeProcess {
		plan.Notes = append(plan.Notes,
			"add a healthcheck to the service that runs your code, or `compose up --wait` will "+
				"return before it is serving. Every repository in this fleet had one on Postgres "+
				"and none on the app, which is exactly the bug the contract exists to prevent.")
	}
	return plan, nil
}

// Write commits a plan to disk, refusing to overwrite unless forced.
func Write(plan Plan, force bool) (Plan, error) {
	var done Plan
	for _, f := range plan.Files {
		if _, err := os.Stat(f.Path); err == nil && !force {
			done.Skipped = append(done.Skipped, f.Path+" (exists; --force to overwrite)")
			continue
		}
		if err := os.MkdirAll(filepath.Dir(f.Path), 0o755); err != nil {
			return done, err
		}
		if err := os.WriteFile(f.Path, []byte(f.Content), 0o644); err != nil {
			return done, err
		}
		done.Files = append(done.Files, PlannedFile{Path: f.Path, Bytes: f.Bytes})
	}
	done.Notes = plan.Notes
	return done, nil
}

// Manifest renders the registry dev block for a scaffolded project.
//
// This is the step people skip, and it is the reason the scaffolder belongs in
// houseparty rather than in a tool of its own: a separate generator would
// either have to duplicate the registry format or leave this undone.
func Manifest(s Scaffold) string {
	var b strings.Builder
	b.WriteString("# Managed by houseparty. Secrets are pointers, never values.\n")
	fmt.Fprintf(&b, "project: %s\nenv: dev\n\ndev:\n", s.Project)
	fmt.Fprintf(&b, "  path: %s\n", s.Dir)
	b.WriteString("  runner: make\n")
	if s.Signup != "" {
		b.WriteString("  # Where an agent registers. There is no dev login bypass and there should\n")
		b.WriteString("  # never be one: walking the same path a person walks is what keeps it tested.\n")
		fmt.Fprintf(&b, "  signup: %s\n", s.Signup)
	}
	b.WriteString("  auth: member\n\nservices:\n")
	fmt.Fprintf(&b, "  - name: app\n    role: app\n    provider: local\n    connect: provider-api\n")
	fmt.Fprintf(&b, "    host: localhost\n    port: %d\n    health:\n      http: http://localhost:%d%s\n",
		s.Port, s.Port, s.Health)
	return b.String()
}
