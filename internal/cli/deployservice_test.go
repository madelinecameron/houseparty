package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/shellquote"
)

// deployServiceFixture is a files service with no unit on an active machine,
// deployed once at commits[0], with commits[1] waiting on its branch.
type deployServiceFixture struct {
	*rollbackFixture
}

func newDeployServiceFixture(t *testing.T) *deployServiceFixture {
	t.Helper()
	f := &deployServiceFixture{newRollbackFixture(t)}
	installRestartFixtures(t)
	f.setManifest(t, "services:", "machines:\n  - {name: box, class: production, provider: physical}\nservices:")
	f.setManifest(t, "    host: box", "    host: box\n    machine: box")
	f.setManifest(t, "      rollback: true\n", "")
	if err := runDeploy(f.ctx, []string{"proj", "prod", "job"}); err != nil {
		t.Fatalf("first deploy: %v\n%s", err, f.out)
	}
	f.commit(t, "new")
	return f
}

func (f *deployServiceFixture) setManifest(t *testing.T, old, repl string) {
	t.Helper()
	path := filepath.Join(f.ctx.Cfg.RegistryPath, "prod.yaml")
	fixtureWrite(t, path, strings.Replace(fixtureRead(t, path), old, repl, 1))
	f.ctx.reg = nil
}

func (f *deployServiceFixture) run(t *testing.T, ctx *Context, expected, action string, flags ...string) (restartReceipt, error) {
	t.Helper()
	var out bytes.Buffer
	c := *ctx
	c.JSON, c.Out, c.reg = true, &out, nil
	err := runDeployService(&c, append([]string{"proj", "prod", "job", expected, action}, flags...))
	var r restartReceipt
	if out.Len() > 0 {
		if decode := json.Unmarshal(out.Bytes(), &r); decode != nil {
			t.Fatalf("receipt %q: %v", &out, decode)
		}
	}
	return r, err
}

// files reads every file the deploy writes into its path.
func (f *deployServiceFixture) files(t *testing.T) map[string]string {
	t.Helper()
	got := map[string]string{}
	err := filepath.WalkDir(f.dest, func(path string, d os.DirEntry, err error) error {
		if err != nil || path == f.dest {
			return err
		}
		rel, _ := filepath.Rel(f.dest, path)
		if d.IsDir() {
			got[rel+"/"] = ""
			return nil
		}
		got[rel] = fixtureRead(t, path)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return got
}

func sameFiles(a, b map[string]string) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func TestDeployServiceShipsTheBranchTipAndUndoesByteForByte(t *testing.T) {
	f := newDeployServiceFixture(t)
	// The tip also adds a file and a directory the earlier revision lacks.
	fixtureWrite(t, filepath.Join(f.repo, "added.txt"), "added\n")
	if err := os.MkdirAll(filepath.Join(f.repo, "extra", "deep"), 0o755); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, filepath.Join(f.repo, "extra", "deep", "x.txt"), "x\n")
	f.commit(t, "new, with more files")
	old, tip := f.commits[0], f.commits[2]
	before := f.files(t)
	if r, err := f.run(t, f.ctx, old, guardAction, "--status"); err != nil || r.State != "not_applied" {
		t.Fatalf("status = %+v, %v", r, err)
	}
	r, err := f.run(t, f.ctx, old, guardAction)
	if err != nil || r.State != "applied" || r.Revision != tip || r.Replaced != old || r.Unit != "" || r.DeployID == "" || r.AppliedAt == nil {
		t.Fatalf("apply = %+v, %v\n%s", r, err, f.out)
	}
	if f.read(t, "REVISION") != tip || f.read(t, "after.log") != "new, with more files" || f.read(t, "extra/deep/x.txt") != "x" {
		t.Fatalf("deployed %q, after ran on %q", f.read(t, "REVISION"), f.read(t, "after.log"))
	}
	if rec := f.lastRecord(t); !rec.OK || rec.ID != r.DeployID || rec.Revision != tip {
		t.Fatalf("deploy record = %+v", rec)
	}
	deployed, records := f.files(t), len(readHistory(t, f.home))
	for _, flags := range [][]string{nil, {"--status"}} {
		again, err := f.run(t, f.ctx, old, guardAction, flags...)
		if err != nil || again.State != "applied" || !again.AppliedAt.Equal(*r.AppliedAt) || !sameFiles(f.files(t), deployed) {
			t.Fatalf("repeat %v = %+v, %v", flags, again, err)
		}
	}
	if got := len(readHistory(t, f.home)); got != records {
		t.Fatalf("a repeat recorded another deploy: %d records, want %d", got, records)
	}
	for range 2 {
		if r, err = f.run(t, f.ctx, old, guardAction, "--undo"); err != nil || r.State != "undone" {
			t.Fatalf("undo = %+v, %v\n%s", r, err, f.out)
		}
		if got := f.files(t); !sameFiles(got, before) {
			t.Fatalf("undone to %v, want %v", got, before)
		}
	}
	if rec := f.lastRecord(t); !rec.OK || rec.Revision != old {
		t.Fatalf("the undo's deploy record = %+v", rec)
	}
	if r, err = f.run(t, f.ctx, old, guardAction); exitCode(err) != ExitRolledBack || r.State != "undone" || !sameFiles(f.files(t), before) {
		t.Fatalf("a replay after an undo = %+v, %v", r, err)
	}
}

func readHistory(t *testing.T, home string) []history.Record {
	t.Helper()
	recs, _, err := history.Read(history.Path(home))
	if err != nil {
		t.Fatal(err)
	}
	return recs
}

func (f *deployServiceFixture) lastRecord(t *testing.T) history.Record {
	t.Helper()
	recs := readHistory(t, f.home)
	return recs[len(recs)-1]
}

func TestDeployServiceChangesNothingUnlessTheBoxRunsTheExpectedRevision(t *testing.T) {
	f := newDeployServiceFixture(t)
	before := f.files(t)
	records := len(readHistory(t, f.home))
	r, err := f.run(t, f.ctx, commitBad, guardAction)
	if exitCode(err) != exitSuperseded || r.State != "" || !sameFiles(f.files(t), before) {
		t.Fatalf("deploy = %+v, %v", r, err)
	}
	if left, _ := filepath.Glob(filepath.Join(os.Getenv("HOME"), ".houseparty", "deploys", "deploy-*")); len(left) != 0 {
		t.Fatalf("a refusal wrote a receipt: %v", left)
	}
	if got := len(readHistory(t, f.home)); got != records {
		t.Fatalf("a refusal recorded a deploy: %d records, want %d", got, records)
	}
	if _, err := f.run(t, f.ctx, f.commits[0], guardAction, "--undo"); exitCode(err) != exitNotRestorable {
		t.Fatalf("undo of nothing = %v", err)
	}
}

func TestDeployServiceThatFailsPutsTheReplacedFilesBack(t *testing.T) {
	f := newDeployServiceFixture(t)
	f.setManifest(t, "after: cat state.txt > after.log", "after: cat state.txt > after.log && ! grep -q broken state.txt")
	f.commit(t, "broken")
	before := f.files(t)
	r, err := f.run(t, f.ctx, f.commits[0], guardAction)
	if exitCode(err) != ExitRolledBack || r.State != "undone" || !sameFiles(f.files(t), before) {
		t.Fatalf("deploy = %+v, %v; files %v, want %v\n%s", r, err, f.files(t), before, f.out)
	}
	if rec := f.lastRecord(t); rec.OK {
		t.Fatalf("a failed deploy recorded %+v", rec)
	}
}

func TestDeployServiceUndoRefusesANewerDeploy(t *testing.T) {
	f := newDeployServiceFixture(t)
	if r, err := f.run(t, f.ctx, f.commits[0], guardAction); err != nil || r.State != "applied" {
		t.Fatalf("apply = %+v, %v", r, err)
	}
	f.commit(t, "newer")
	if err := runDeploy(f.ctx, []string{"proj", "prod", "job"}); err != nil {
		t.Fatal(err)
	}
	if _, err := f.run(t, f.ctx, f.commits[0], guardAction, "--undo"); exitCode(err) != exitSuperseded || f.read(t, "REVISION") != f.commits[2] {
		t.Fatalf("undo over a newer deploy = %v, REVISION %s", err, f.read(t, "REVISION"))
	}
}

func TestDeployServiceGuardAppliesThenUndoesUnderOneLock(t *testing.T) {
	f := newDeployServiceFixture(t)
	before := f.files(t)
	input, client := restartTestPipe(t)
	replies, output := restartTestPipe(t)
	ctx := *f.ctx
	ctx.JSON, ctx.In, ctx.Out, ctx.Err, ctx.reg = true, input, output, io.Discard, nil
	done := make(chan error, 1)
	go func() {
		defer output.Close()
		done <- runDeployService(&ctx, []string{"proj", "prod", "job", f.commits[0], guardAction, "--guard"})
	}()
	read := json.NewDecoder(replies)
	expect := func(request, state string) {
		t.Helper()
		if request != "" {
			if _, err := io.WriteString(client, request+"\n"); err != nil {
				t.Fatal(err)
			}
		}
		var r restartReceipt
		if err := read.Decode(&r); err != nil || r.State != state || r.ActionID != guardAction || r.Revision != f.commits[1] || r.Replaced != f.commits[0] {
			t.Fatalf("%s = %+v, %v, want %s", request, r, err, state)
		}
		assertCanonicalLock(t, filepath.Join(os.Getenv("HOME"), ".houseparty", "deploys"), true)
	}
	expect("", "ready")
	expect("apply", "applied")
	if got := f.read(t, "REVISION"); got != f.commits[1] {
		t.Fatalf("deployed %s", got)
	}
	expect("check", "ready")
	expect("undo", "undone")
	if got := f.files(t); !sameFiles(got, before) {
		t.Fatalf("undone to %v, want %v", got, before)
	}
	if _, err := io.WriteString(client, "release\n"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if rec := f.lastRecord(t); rec.ID == "" || !rec.OK || rec.Revision != f.commits[0] || rec.Error != "" {
		t.Fatalf("a session that applied and undid recorded %+v", rec)
	}
}

func TestDeployServiceOnBoxFetchesIntoItsOwnClone(t *testing.T) {
	here, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	f := newDeployServiceFixture(t)
	f.setManifest(t, "{name: box, class", "{name: "+here+", class")
	f.setManifest(t, "    host: box\n    machine: box", "    host: "+here+"\n    machine: "+here)
	f.setManifest(t, "checkout: ", "checkout: /nonexistent")
	ssh := filepath.Join(t.TempDir(), "ssh")
	fixtureWrite(t, ssh, "#!/bin/sh\nexit 97\n")
	if err := os.Chmod(ssh, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(ssh)+string(os.PathListSeparator)+os.Getenv("PATH"))
	r, err := f.run(t, f.ctx, f.commits[0], guardAction, "--on-box")
	if err != nil || r.State != "applied" || f.read(t, "REVISION") != f.commits[1] {
		t.Fatalf("deploy = %+v, %v\n%s", r, err, f.out)
	}
	clone := filepath.Join(os.Getenv("HOME"), ".houseparty", "checkouts", "proj.prod.job.git")
	if got := gitT(t, clone, "rev-parse", "refs/remotes/origin/main"); got != f.commits[1] {
		t.Fatalf("the box clone has %q", got)
	}
	if r, err := f.run(t, f.ctx, f.commits[0], guardAction, "--on-box", "--undo"); err != nil || r.State != "undone" || f.read(t, "REVISION") != f.commits[0] {
		t.Fatalf("undo = %+v, %v", r, err)
	}
}

// guard runs a --guard session that sends requests, one reply each, then
// release, and returns the states it read.
func (f *deployServiceFixture) guard(t *testing.T, requests []string, after func(string)) []string {
	t.Helper()
	input, client := restartTestPipe(t)
	replies, output := restartTestPipe(t)
	ctx := *f.ctx
	ctx.JSON, ctx.In, ctx.Out, ctx.Err, ctx.reg = true, input, output, io.Discard, nil
	done := make(chan error, 1)
	go func() {
		defer output.Close()
		done <- runDeployService(&ctx, []string{"proj", "prod", "job", f.commits[0], guardAction, "--guard"})
	}()
	read := json.NewDecoder(replies)
	var states []string
	for _, request := range append([]string{""}, requests...) {
		if request != "" {
			if _, err := io.WriteString(client, request+"\n"); err != nil {
				t.Fatal(err)
			}
		}
		var r restartReceipt
		if err := read.Decode(&r); err != nil {
			t.Fatalf("%s: %v", request, err)
		}
		states = append(states, r.State)
		if after != nil {
			after(request)
		}
	}
	if _, err := io.WriteString(client, "release\n"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	return states
}

func TestDeployServiceGuardRecordsAFailedApply(t *testing.T) {
	f := newDeployServiceFixture(t)
	f.setManifest(t, "after: cat state.txt > after.log", "after: cat state.txt > after.log && ! grep -q broken state.txt")
	f.commit(t, "broken")
	before := f.files(t)
	if states := f.guard(t, []string{"apply"}, nil); states[1] != "undone" || !sameFiles(f.files(t), before) {
		t.Fatalf("states %v, files %v, want %v", states, f.files(t), before)
	}
	if rec := f.lastRecord(t); rec.OK || rec.Error == "" {
		t.Fatalf("a failed guarded apply recorded %+v", rec)
	}
}

// After release, the record comes from the session's own replies: a deploy
// that takes the lock at once does not stop it.
func TestDeployServiceGuardRecordsWithoutTakingTheLockAgain(t *testing.T) {
	f := newDeployServiceFixture(t)
	flock, err := exec.LookPath("flock")
	if err != nil {
		t.Fatal(err)
	}
	busy := filepath.Join(t.TempDir(), "busy")
	wrapper := filepath.Join(t.TempDir(), "flock")
	fixtureWrite(t, wrapper, "#!/bin/sh\n[ ! -e "+shellquote.Quote(busy)+" ] || exit 1\nexec "+shellquote.Quote(flock)+" \"$@\"\n")
	if err := os.Chmod(wrapper, 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(wrapper)+string(os.PathListSeparator)+os.Getenv("PATH"))
	states := f.guard(t, []string{"apply"}, func(request string) {
		if request == "apply" {
			fixtureWrite(t, busy, "")
		}
	})
	if states[1] != "applied" {
		t.Fatalf("states = %v", states)
	}
	if rec := f.lastRecord(t); !rec.OK || rec.Revision != f.commits[1] {
		t.Fatalf("record = %+v", rec)
	}
}

func TestDeployServiceRefusals(t *testing.T) {
	f := newDeployServiceFixture(t)
	for _, flags := range [][]string{{"--force"}, {"--undo", "--status"}, {"--guard", "--expect-unit", "job.service"}} {
		if _, err := f.run(t, f.ctx, f.commits[0], guardAction, flags...); err == nil {
			t.Errorf("%v accepted", flags)
		}
	}
	if _, err := f.run(t, f.ctx, "75034fbf", guardAction); err == nil || !strings.Contains(err.Error(), "full commit") {
		t.Errorf("short revision = %v", err)
	}
	for _, edit := range [][2]string{
		{"    machine: box", "    machine: box\n    env: {MODE: live}"},
		{"      method: files", "      method: files\n      rollback: true"},
		{"    machine: box", "    machine: box\n    restart: {drain: {cmd: 'true'}, ready: {cmd: 'true'}, resume: {cmd: 'true'}}"},
	} {
		f.setManifest(t, edit[0], edit[1])
		if _, err := f.run(t, f.ctx, f.commits[0], guardAction); exitCode(err) != exitNotGuarded || f.read(t, "REVISION") != f.commits[0] {
			t.Errorf("%s = %v", edit[1], err)
		}
		f.setManifest(t, edit[1], edit[0])
	}
	f.setManifest(t, "provider: physical}", "provider: physical, status: suspended, status_reason: repair}")
	if _, err := f.run(t, f.ctx, f.commits[0], guardAction); exitCode(err) != exitNotGuarded {
		t.Errorf("suspended machine = %v", err)
	}
}
