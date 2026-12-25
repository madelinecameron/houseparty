package cli

import (
	"bytes"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/history"
)

var (
	imageGood = "sha256:" + strings.Repeat("a", 64)
	imageBad  = "sha256:" + strings.Repeat("b", 64)
)

// restoreFixture is a box whose newest deploy failed its watch and could not
// be rolled back.
type restoreFixture struct {
	*watchFixture
	failed history.Record
	good   string
	bad    string
	state  func(*testing.T) string
	unit   string
}

func (f *restoreFixture) restore(t *testing.T, action string, flags ...string) (restartReceipt, error) {
	t.Helper()
	var out bytes.Buffer
	ctx := *f.ctx
	ctx.JSON, ctx.Out, ctx.reg = true, &out, nil
	err := runRestoreService(&ctx, append([]string{"proj", "prod", "job", f.failed.ID, action}, flags...))
	var r restartReceipt
	if out.Len() > 0 {
		if decode := json.Unmarshal(out.Bytes(), &r); decode != nil {
			t.Fatalf("receipt %q: %v", &out, decode)
		}
	}
	return r, err
}

func (f *restoreFixture) box(name string) string {
	return filepath.Join(os.Getenv("HOME"), ".houseparty", "deploys", "proj.prod.job."+name)
}

func (f *restoreFixture) failDeploy(t *testing.T, breakRollback func()) {
	t.Helper()
	f.probes = 0
	f.probeSequence([]bool{false, false, false}, map[int]func(){3: breakRollback})
	if err := f.deploy(t, "--watch=250ms"); exitCode(err) != ExitRollbackFailed {
		t.Fatalf("watch = %v\n%s", err, f.out)
	}
	f.failed = f.joined(t)
}

func filesRestoreFixture(t *testing.T) *restoreFixture {
	t.Helper()
	f := &restoreFixture{watchFixture: newWatchFixture(t), unit: guardUnit}
	installRestartFixtures(t)
	allowRestarts(t, f.watchFixture, "internal")
	f.probeSequence(nil, nil)
	if err := f.deploy(t, "--watch=30ms"); err != nil {
		t.Fatalf("predecessor watch: %v\n%s", err, f.out)
	}
	f.commit(t, "good, but broken")
	clone := filepath.Join(filepath.Dir(f.repo), "clone")
	f.failDeploy(t, func() {
		if err := os.Rename(clone, clone+".gone"); err != nil {
			t.Error(err)
		}
	})
	f.good, f.bad = f.commits[1], f.commits[2]
	f.state = func(t *testing.T) string {
		return f.read(t, "REVISION") + " " + f.read(t, "after.log")
	}
	return f
}

const fakeCompose = `s="$HOME/docker"
case "$*" in
	'compose pull web') cat "$s/next" >"$s/ref";;
	'compose up --dry-run'*) ;;
	'compose up -d web'|'compose up -d --pull never web')
		[ ! -e "$s/refuse-$(cat "$s/ref")" ] || exit 1
		cat "$s/ref" >"$s/running";;
	'compose ps -a -q web') echo cid;;
	'inspect -f {{.Image}} cid') cat "$s/running";;
	'inspect -f {{.Config.Image}} cid') echo app:main;;
	'image inspect -f {{.Id}} app:main') cat "$s/ref";;
	'image inspect sha256:'*) shift 2; for i; do [ ! -e "$s/pruned-$i" ] || exit 1; done;;
	'tag sha256:'*' app:main') echo "$2" >"$s/ref";;
	*) echo "unexpected docker $*" >&2; exit 9;;
esac
`

func composeRestoreFixture(t *testing.T) *restoreFixture {
	t.Helper()
	f := &restoreFixture{watchFixture: newWatchFixture(t), unit: "compose:web", good: imageGood, bad: imageBad}
	installRestartFixtures(t)
	docker := t.TempDir()
	if err := os.WriteFile(filepath.Join(docker, "docker"), []byte("#!/bin/sh\n"+fakeCompose), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", docker+string(os.PathListSeparator)+os.Getenv("PATH"))
	if err := os.MkdirAll(f.docker(""), 0o700); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, filepath.Join(f.ctx.Cfg.RegistryPath, "prod.yaml"), `project: proj
env: prod
machines:
  - {name: box, class: internal, provider: physical}
services:
  - name: job
    role: app
    connect: ssh
    machine: box
    host: box
    user: me
    source: {repo: https://github.com/o/job}
    health: {cmd: test -s "$HOME/docker/running"}
    deploy: {method: compose, path: `+t.TempDir()+`, service: web, rollback: true}
`)
	f.ctx.reg = nil
	restartStage(t, f.watchFixture, "internal")
	f.probeSequence(nil, nil)
	fixtureWrite(t, f.docker("next"), imageGood+"\n")
	if err := f.deploy(t, "--watch=30ms"); err != nil {
		t.Fatalf("predecessor watch: %v\n%s", err, f.out)
	}
	fixtureWrite(t, f.docker("next"), imageBad+"\n")
	refuse := f.docker("refuse-" + imageGood)
	f.failDeploy(t, func() { fixtureWrite(t, refuse, "") })
	if err := os.Remove(refuse); err != nil {
		t.Fatal(err)
	}
	f.state = func(t *testing.T) string {
		return strings.TrimSpace(fixtureRead(t, f.docker("running"))) + " " + strings.TrimSpace(fixtureRead(t, f.docker("ref")))
	}
	return f
}

func (f *restoreFixture) docker(name string) string {
	return filepath.Join(os.Getenv("HOME"), "docker", name)
}

var restoreFixtures = map[string]func(*testing.T) *restoreFixture{
	"files": filesRestoreFixture, "compose": composeRestoreFixture,
}

func TestRestorePutsTheLastGoodRevisionBackAndUndoes(t *testing.T) {
	for method, fixture := range restoreFixtures {
		t.Run(method, func(t *testing.T) {
			f := fixture(t)
			before := f.state(t)
			if !strings.HasPrefix(before, f.bad) {
				t.Fatalf("the failed rollback left %q, want %s", before, f.bad)
			}
			if r, err := f.restore(t, guardAction, "--status"); err != nil || r.State != "not_applied" || f.state(t) != before {
				t.Fatalf("status = %+v, %v", r, err)
			}
			r, err := f.restore(t, guardAction)
			if err != nil || r.State != "applied" || r.AppliedAt == nil || r.Revision != f.good || r.Replaced != f.bad || r.Unit != f.unit {
				t.Fatalf("apply = %+v, %v\n%s", r, err, f.out)
			}
			restored := f.state(t)
			if !strings.HasPrefix(restored, f.good) {
				t.Fatalf("restored %q, want %s", restored, f.good)
			}
			for _, flags := range [][]string{nil, {"--status"}} {
				if again, err := f.restore(t, guardAction, flags...); err != nil || again.State != "applied" || f.state(t) != restored {
					t.Fatalf("repeat %v = %+v, %v", flags, again, err)
				}
			}
			for range 2 {
				if r, err = f.restore(t, guardAction, "--undo"); err != nil || r.State != "undone" || f.state(t) != before {
					t.Fatalf("undo = %+v, %v; state %q, want %q", r, err, f.state(t), before)
				}
			}
			if r, err = f.restore(t, guardAction, "--status"); err != nil || r.State != "undone" {
				t.Fatalf("status after undo = %+v, %v", r, err)
			}
			if r, err = f.restore(t, guardAction); exitCode(err) != ExitRolledBack || r.State != "undone" || f.state(t) != before {
				t.Fatalf("a replay after an undo = %+v, %v", r, err)
			}
		})
	}
}

func TestRestoreRefusals(t *testing.T) {
	other := strings.Repeat("c", 16)
	for _, c := range []struct {
		name string
		code int
		edit func(*testing.T, *restoreFixture)
	}{
		{"not internal", exitNotGuarded, func(t *testing.T, f *restoreFixture) { restartStage(t, f.watchFixture, "live") }},
		{"rollback off", exitNotRestorable, func(t *testing.T, f *restoreFixture) {
			path := filepath.Join(f.ctx.Cfg.RegistryPath, "prod.yaml")
			fixtureWrite(t, path, strings.Replace(fixtureRead(t, path), "rollback: true", "rollback: false", 1))
		}},
		{"newer deploy", exitSuperseded, func(t *testing.T, f *restoreFixture) {
			fixtureWrite(t, f.box("marker"), strings.Replace(fixtureRead(t, f.box("marker")), f.failed.ID, other, 1))
		}},
		{"active watch", exitNotRestorable, func(t *testing.T, f *restoreFixture) {
			binding, _, _ := strings.Cut(fixtureRead(t, f.box("recovery")), "\n")
			fixtureWrite(t, f.box("recovery"), binding+"\npending\n")
		}},
		{"no last good revision", exitNotRestorable, func(t *testing.T, f *restoreFixture) {
			if err := os.Remove(f.box("recovery")); err != nil {
				t.Fatal(err)
			}
		}},
		{"evidence of another deploy", exitNotRestorable, func(t *testing.T, f *restoreFixture) {
			fixtureWrite(t, f.box("recovery"), strings.Replace(fixtureRead(t, f.box("recovery")), f.failed.ID, other, 1))
		}},
		{"revision no longer on the box", exitNotRestorable, func(t *testing.T, f *restoreFixture) {
			if f.unit == guardUnit {
				if err := os.Remove(filepath.Join(f.box("archives"), f.good+".tar")); err != nil {
					t.Fatal(err)
				}
				return
			}
			fixtureWrite(t, f.docker("pruned-"+f.good), "")
		}},
	} {
		for method, fixture := range restoreFixtures {
			t.Run(c.name+"/"+method, func(t *testing.T) {
				f := fixture(t)
				c.edit(t, f)
				before := f.state(t)
				if r, err := f.restore(t, guardAction); err == nil || exitCode(err) != c.code || r.State != "" {
					t.Fatalf("restore = %+v, %v, want exit %d", r, err, c.code)
				}
				if got := f.state(t); got != before {
					t.Fatalf("a refusal changed %q to %q", before, got)
				}
				if left, _ := filepath.Glob(filepath.Join(filepath.Dir(f.box("marker")), "restore-*")); len(left) != 0 {
					t.Fatalf("a refusal wrote a receipt: %v", left)
				}
			})
		}
	}
}

func TestRestoreThatFailsPutsTheReplacedRevisionBack(t *testing.T) {
	f := composeRestoreFixture(t)
	before := f.state(t)
	fixtureWrite(t, f.docker("refuse-"+f.good), "")
	r, err := f.restore(t, guardAction)
	if exitCode(err) != ExitRolledBack || r.State != "undone" || f.state(t) != before {
		t.Fatalf("restore = %+v, %v; state %q, want %q", r, err, f.state(t), before)
	}

	fixtureWrite(t, f.docker("refuse-"+f.bad), "")
	if r, err = f.restore(t, "operator:42/3"); exitCode(err) != exitReceiptUnknown {
		t.Fatalf("restore and undo both failed = %+v, %v", r, err)
	}
	if r, err = f.restore(t, "operator:42/3", "--status"); exitCode(err) != exitReceiptUnknown {
		t.Fatalf("status of an unfinished action = %+v, %v", r, err)
	}
}

func TestRestoreGuardAppliesThenUndoesUnderOneLock(t *testing.T) {
	for method, fixture := range restoreFixtures {
		t.Run(method, func(t *testing.T) {
			f := fixture(t)
			before := f.state(t)
			input, client := restartTestPipe(t)
			replies, output := restartTestPipe(t)
			ctx := *f.ctx
			ctx.JSON, ctx.In, ctx.Out, ctx.Err = true, input, output, io.Discard
			done := make(chan error, 1)
			go func() {
				defer output.Close()
				done <- runRestoreService(&ctx, []string{"proj", "prod", "job", f.failed.ID, guardAction, "--guard", "--expect-unit", f.unit})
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
				if err := read.Decode(&r); err != nil || r.State != state || r.ActionID != guardAction || r.ExpectedDeployID != f.failed.ID {
					t.Fatalf("%s = %+v, %v, want %s", request, r, err, state)
				}
				assertCanonicalLock(t, filepath.Dir(f.box("lock")), true)
			}
			expect("", "ready")
			expect("check", "ready")
			expect("apply", "applied")
			if got := f.state(t); !strings.HasPrefix(got, f.good) {
				t.Fatalf("restored %q", got)
			}
			expect("check", "ready")
			expect("undo", "undone")
			if got := f.state(t); got != before {
				t.Fatalf("undone to %q, want %q", got, before)
			}
			if _, err := io.WriteString(client, "release\n"); err != nil {
				t.Fatal(err)
			}
			if err := <-done; err != nil {
				t.Fatal(err)
			}
			assertCanonicalLock(t, filepath.Dir(f.box("lock")), false)
		})
	}
}

func TestFilesDeployKeepsOnlyTheArchivesARestoreNeeds(t *testing.T) {
	f := filesRestoreFixture(t)
	kept, err := filepath.Glob(filepath.Join(f.box("archives"), "*"))
	if err != nil || len(kept) != 2 {
		t.Fatalf("kept %v, %v", kept, err)
	}
	for _, path := range kept {
		info, err := os.Stat(path)
		if err != nil || info.Mode().Perm() != 0o600 {
			t.Errorf("%s: %v, %v", path, info, err)
		}
	}
}

func TestRestoreOnBoxRunsWithoutSSHOnTheServiceMachineOnly(t *testing.T) {
	here, err := os.Hostname()
	if err != nil {
		t.Fatal(err)
	}
	f := filesRestoreFixture(t)
	before := f.state(t)
	ssh := filepath.Join(t.TempDir(), "ssh")
	if err := os.WriteFile(ssh, []byte("#!/bin/sh\nexit 97\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", filepath.Dir(ssh)+string(os.PathListSeparator)+os.Getenv("PATH"))
	if _, err := f.restore(t, guardAction, "--on-box"); err == nil || !strings.Contains(err.Error(), "runs on box") || f.state(t) != before {
		t.Fatalf("on another host: %v, state %q", err, f.state(t))
	}
	f.setManifest(t, "{name: box, class: internal", "{name: "+here+", class: internal")
	f.setManifest(t, "    host: box\n    machine: box", "    host: "+here+"\n    machine: "+here)
	if r, err := f.restore(t, guardAction, "--on-box"); err != nil || r.State != "applied" || !strings.HasPrefix(f.state(t), f.good) {
		t.Fatalf("restore = %+v, %v, state %q", r, err, f.state(t))
	}
	if r, err := f.restore(t, guardAction, "--on-box", "--undo"); err != nil || r.State != "undone" || !strings.HasPrefix(f.state(t), f.bad) {
		t.Fatalf("undo = %+v, %v, state %q", r, err, f.state(t))
	}
}

func TestRestoreDryRunAndUsage(t *testing.T) {
	f := composeRestoreFixture(t)
	before := f.state(t)
	ctx := *f.ctx
	ctx.DryRun, ctx.JSON, ctx.Out = true, true, &bytes.Buffer{}
	args := []string{"proj", "prod", "job", f.failed.ID, guardAction}
	if err := runRestoreService(&ctx, args); err != nil || f.state(t) != before || !strings.Contains(ctx.Out.(*bytes.Buffer).String(), `"planned"`) {
		t.Fatalf("dry run = %v, %s", err, ctx.Out)
	}
	for _, flags := range [][]string{{"--force"}, {"--undo", "--status"}, {"--guard"}, {"--guard", "--expect-unit", "compose:other"}, {"--on-box", "--on-box"}} {
		if _, err := f.restore(t, guardAction, flags...); err == nil {
			t.Errorf("%v accepted", flags)
		}
	}
}
