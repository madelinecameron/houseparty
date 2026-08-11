package devkit

import (
	"strings"
	"testing"
)

// These cases all came out of retrofitting real repositories, and every one of
// them is a place the checker was wrong in a way that mattered: a false
// positive teaches people to ignore the checker, which is worse than not having
// one.

const bounded = `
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
help:
	@echo hi
`

func TestFileExistenceTestIsNotALogFollow(t *testing.T) {
	// mailbox's logs target is `test -f $(LOG) && tail -n 200 $(LOG)`. The -f is
	// a file test; the tail is bounded. Flagging it said the opposite.
	body := strings.Replace(bounded,
		"docker compose logs --tail 200",
		"@test -f .dev/app.log && tail -n 200 .dev/app.log || echo \"no log yet\"", 1)
	rep, _ := Check(write(t, body))
	if hasFinding(rep, "logs", "follow") {
		t.Fatalf("`test -f` was read as following: %+v", rep.Findings)
	}
	if !rep.Conforms() {
		t.Fatalf("a correct bounded logs target failed: %+v", rep.Findings)
	}
}

func TestARealFollowIsStillCaught(t *testing.T) {
	body := strings.Replace(bounded, "docker compose logs --tail 200",
		"@test -f app.log && tail -n 200 -f app.log", 1)
	rep, _ := Check(write(t, body))
	if !hasFinding(rep, "logs", "follow") {
		t.Fatal("a genuine tail -f slipped through the file-test exception")
	}
}

func TestBackgroundingWithAReadinessPollIsAccepted(t *testing.T) {
	// The non-containerised case: start the process, then poll until it answers.
	// That keeps the contract as well as --wait does, and rejecting it would push
	// people towards worse implementations to satisfy the checker.
	body := strings.Replace(bounded, "docker compose up -d --wait", `nohup ./server >>app.log 2>&1 & echo $$! > app.pid
	@for i in $$(seq 1 60); do curl -fsS http://localhost:8080/healthz >/dev/null && exit 0; sleep 1; done; exit 1`, 1)
	rep, _ := Check(write(t, body))
	if hasFinding(rep, "up", "background") {
		t.Fatalf("a backgrounded start with a readiness poll was rejected: %+v", rep.Findings)
	}
}

func TestBackgroundingWithoutAPollIsStillCaught(t *testing.T) {
	body := strings.Replace(bounded, "docker compose up -d --wait",
		"nohup ./server >>app.log 2>&1 & echo $$! > app.pid", 1)
	rep, _ := Check(write(t, body))
	if !hasFinding(rep, "up", "background") {
		t.Fatalf("a fire-and-forget start was accepted: %+v", rep.Findings)
	}
}

func TestAnUnrelatedAndAndDoesNotSuppressTheBackgroundCheck(t *testing.T) {
	// The original bug: the check looked at the whole recipe for `&&`, so any
	// target containing one anywhere stopped being checked at all.
	body := strings.Replace(bounded, "docker compose up -d --wait",
		"mkdir -p .dev && chmod 700 .dev\n\tnohup ./server >>app.log 2>&1 & echo $$! > app.pid", 1)
	rep, _ := Check(write(t, body))
	if !hasFinding(rep, "up", "background") {
		t.Fatalf("an unrelated && hid a fire-and-forget start: %+v", rep.Findings)
	}
}

func TestRedirectionIsNotBackgrounding(t *testing.T) {
	body := strings.Replace(bounded, "docker compose up -d --wait",
		"./migrate >/dev/null 2>&1\n\tdocker compose up -d --wait", 1)
	rep, _ := Check(write(t, body))
	if hasFinding(rep, "up", "background") {
		t.Fatalf("`2>&1` was read as backgrounding: %+v", rep.Findings)
	}
}

func TestACommentExplainingTheRuleIsNotAViolation(t *testing.T) {
	// The compose template's `down` carries a comment saying why it does not
	// pass -v. The checker read the explanation as the command and reported the
	// exact opposite of the truth. A checker that punishes documentation is a
	// checker that gets documentation deleted.
	body := strings.Replace(bounded, "docker compose down",
		"@# No -v here. Wiping the database is `make nuke`.\n\tdocker compose down", 1)
	rep, _ := Check(write(t, body))
	if hasFinding(rep, "down", "volume") {
		t.Fatalf("a comment about -v was read as passing -v: %+v", rep.Findings)
	}
}

func TestACommentDoesNotHideARealViolation(t *testing.T) {
	body := strings.Replace(bounded, "docker compose down",
		"@# this one really does wipe\n\tdocker compose down -v", 1)
	rep, _ := Check(write(t, body))
	if !hasFinding(rep, "down", "volume") {
		t.Fatal("stripping comments also hid the real command")
	}
}

func TestAPollAgainstAVariableCountsAsWaiting(t *testing.T) {
	// The generated process template polls a variable, so neither the literal
	// health path nor --wait appears anywhere in the recipe.
	body := strings.Replace(bounded, "docker compose up -d --wait",
		"nohup ./server & echo $$! > app.pid\n\t@for i in $$(seq 1 60); do curl -fsS $(DEV_HEALTH) >/dev/null && exit 0; sleep 1; done; exit 1", 1)
	rep, _ := Check(write(t, body))
	if hasFinding(rep, "up", "background") {
		t.Fatalf("a readiness poll against a variable was not recognised: %+v", rep.Findings)
	}
}
