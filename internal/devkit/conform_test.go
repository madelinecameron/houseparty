package devkit

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func write(t *testing.T, body string) string {
	t.Helper()
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "Makefile"), []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

const conforming = `
.PHONY: up down logs status url test verify verify-full help

up:
	docker compose up -d --wait

down:
	docker compose down

logs:
	docker compose logs --tail 200

status:
	docker compose ps

url:
	@echo http://localhost:8080

test:
	go test ./...

verify:
	go test ./...

verify-full: verify

help:
	@echo targets
`

func TestAConformingMakefilePasses(t *testing.T) {
	rep, err := Check(write(t, conforming))
	if err != nil {
		t.Fatal(err)
	}
	if !rep.Conforms() {
		t.Fatalf("missing=%v findings=%+v", rep.Missing, rep.Findings)
	}
}

func TestNoMakefileIsTheWholeProblem(t *testing.T) {
	rep, err := Check(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if rep.Conforms() || rep.HasMake {
		t.Fatal("an empty directory was reported as conforming")
	}
	if len(rep.Missing) != len(Names()) {
		t.Fatalf("expected every verb missing, got %v", rep.Missing)
	}
}

func TestMissingVerbsAreNamed(t *testing.T) {
	rep, err := Check(write(t, "up:\n\ttrue\n"))
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(rep.Missing, ",")
	for _, want := range []string{"down", "logs", "status", "url", "verify", "verify-full", "help"} {
		if !strings.Contains(got, want) {
			t.Errorf("missing verb %q not reported (got %q)", want, got)
		}
	}
	if strings.Contains(got, "test") {
		t.Error("test is optional and should not be reported missing")
	}
}

// --- the false-conformance cases ---------------------------------------------
//
// Each of these declares every verb, so a checker that only counted names would
// pass it. They are the reason the checker reads recipes.

func TestComposeUpWithoutWaitIsCaught(t *testing.T) {
	body := strings.Replace(conforming, "docker compose up -d --wait", "docker compose up -d", 1)
	rep, _ := Check(write(t, body))
	if !hasFinding(rep, "up", "--wait") {
		t.Fatalf("compose up without --wait was accepted: %+v", rep.Findings)
	}
}

func TestBackgroundingIsCaught(t *testing.T) {
	body := strings.Replace(conforming, "docker compose up -d --wait", "./server &", 1)
	rep, _ := Check(write(t, body))
	if !hasFinding(rep, "up", "background") {
		t.Fatalf("a backgrounded process was accepted: %+v", rep.Findings)
	}
}

func TestUnboundedLogsAreCaught(t *testing.T) {
	body := strings.Replace(conforming, "docker compose logs --tail 200", "docker compose logs", 1)
	rep, _ := Check(write(t, body))
	if !hasFinding(rep, "logs", "unbounded") {
		t.Fatalf("unbounded logs were accepted: %+v", rep.Findings)
	}
}

func TestFollowingLogsAreCaught(t *testing.T) {
	body := strings.Replace(conforming, "docker compose logs --tail 200", "docker compose logs --tail 200 -f", 1)
	rep, _ := Check(write(t, body))
	if !hasFinding(rep, "logs", "follow") {
		t.Fatalf("logs that follow forever were accepted: %+v", rep.Findings)
	}
}

func TestDownThatDestroysDataIsCaught(t *testing.T) {
	body := strings.Replace(conforming, "docker compose down", "docker compose down -v", 1)
	rep, _ := Check(write(t, body))
	if !hasFinding(rep, "down", "volume") {
		t.Fatalf("a down that wipes the database was accepted: %+v", rep.Findings)
	}
}

// --- parsing -----------------------------------------------------------------

func TestPhonyIsNotATarget(t *testing.T) {
	rep, _ := Check(write(t, conforming))
	for _, tg := range rep.Targets {
		if strings.HasPrefix(tg, ".") {
			t.Fatalf("declaration %q was counted as a target", tg)
		}
	}
}

func TestRecipeLinesAreNotMistakenForTargets(t *testing.T) {
	// A recipe line containing a colon (a URL, a docker ref) must not register
	// as a target, or every repo would appear to implement verbs it does not.
	body := "up:\n\t@echo http://localhost:8080\n\tdocker run redis:7\n"
	targets, _, err := Targets(write(t, body))
	if err != nil {
		t.Fatal(err)
	}
	if len(targets) != 1 || targets[0] != "up" {
		t.Fatalf("expected only [up], got %v", targets)
	}
}

func TestCommentsAreIgnored(t *testing.T) {
	body := "# fake: not a target\nup:\n\ttrue\n"
	targets, _, _ := Targets(write(t, body))
	if len(targets) != 1 || targets[0] != "up" {
		t.Fatalf("a comment was parsed as a target: %v", targets)
	}
}

func TestExplainCoversEveryVerb(t *testing.T) {
	out := Explain()
	for _, n := range Names() {
		if !strings.Contains(out, "make "+n) {
			t.Errorf("contract explanation omits %q", n)
		}
	}
}

func hasFinding(r Report, verb, substr string) bool {
	for _, f := range r.Findings {
		if f.Verb == verb && (strings.Contains(f.What, substr) || strings.Contains(f.Why, substr)) {
			return true
		}
	}
	return false
}
