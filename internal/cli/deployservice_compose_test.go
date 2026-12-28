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
	"time"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/secrets"
)

var (
	imageRunning = "sha256:" + strings.Repeat("c", 64)
	imageTip     = "sha256:" + strings.Repeat("d", 64)
)

// fakeComposeBox is docker on a box whose compose file reads the app image
// from APP_IMAGE in .env unless a deploy pinned it. $HOME/docker holds the
// local tags (images/), the registry (remote/), each image's revision label
// and the container: the image it runs and the ref it ran as.
const fakeComposeBox = `s="$HOME/docker"
enc() { printf '%s' "$1" | tr '/:' '__'; }
want() {
	r=$(sed -n 's/^ *image: *//p' docker-compose.yml | head -n 1)
	case "$r" in '${'*) r=$(sed -n 's/^APP_IMAGE=//p' .env);; esac
}
case "$*" in
	'compose ps -a -q web'|'compose ps -q web') echo cid;;
	'compose up --dry-run --no-recreate --no-deps -d web') ;;
	'compose pull web') want; cp "$s/remote/$(enc "$r")" "$s/images/$(enc "$r")";;
	'compose up -d web'|'compose up -d --pull never web')
		want; id=$(cat "$s/images/$(enc "$r")") || exit 1
		echo "$id" >"$s/running"; echo "$r" >"$s/ref";;
	'inspect -f {{.Image}} cid') cat "$s/running";;
	'inspect -f {{.Image}} '*' cid') i=$(cat "$s/running"); echo "$i $(cat "$s/label-$i") $(cat "$s/ref")";;
	'inspect --format '*' cid') echo "$(cat "$s/label-$(cat "$s/running")") $(cat "$s/ref")";;
	'image inspect -f {{.Id}} '*) cat "$s/images/$(enc "$5")";;
	'image inspect sha256:'*) cat "$s"/images/* | grep -qx "$3";;
	'tag sha256:'*) echo "$2" >"$s/images/$(enc "$3")";;
	*) echo "unexpected docker $*" >&2; exit 9;;
esac
`

const composeDeployFile = "services:\n  web:\n    image: ${APP_IMAGE:?set in .env}\n    profiles: [app]\n"

// composeDeployFixture runs the image for commits[0] and uses commits[1]
// as the branch tip with its image available in the registry.
type composeDeployFixture struct {
	ctx     *Context
	out     *bytes.Buffer
	home    string
	dir     string
	reg     string
	commits []string
}

func newComposeDeployFixture(t *testing.T) *composeDeployFixture {
	t.Helper()
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	f := &composeDeployFixture{home: isolatedHome(t), out: &bytes.Buffer{}}
	localSSH(t)
	installRestartFixtures(t)
	t.Setenv("TMPDIR", t.TempDir())
	bin := t.TempDir()
	fixtureWrite(t, filepath.Join(bin, "docker"), "#!/bin/sh\n"+fakeComposeBox)
	if err := os.Chmod(filepath.Join(bin, "docker"), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))

	repo := filepath.Join(t.TempDir(), "repo")
	gitT(t, filepath.Dir(repo), "init", "-q", "-b", "main", repo)
	for _, state := range []string{"running", "merged"} {
		fixtureWrite(t, filepath.Join(repo, "state.txt"), state+"\n")
		gitT(t, repo, "add", ".")
		gitT(t, repo, "commit", "-q", "-m", state)
		f.commits = append(f.commits, gitT(t, repo, "rev-parse", "HEAD"))
	}

	f.dir, f.reg = t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(f.reg, "files"), 0o700); err != nil {
		t.Fatal(err)
	}
	fixtureWrite(t, filepath.Join(f.reg, "files", "compose"), composeDeployFile)
	fixtureWrite(t, filepath.Join(f.reg, "files", "runbook.md"), "runbook\n")
	fixtureWrite(t, filepath.Join(f.reg, "prod.yaml"), `project: proj
env: prod
machines:
  - {name: box, class: production, provider: physical}
services:
  - name: job
    role: app
    connect: ssh
    machine: box
    host: box
    user: me
    source: {repo: `+repo+`, branch: main}
    health: {cmd: 'test ! -e "$HOME/docker/sick-$(cat "$HOME/docker/running")"'}
    env: {MODE: live}
    deploy:
      method: compose
      path: `+f.dir+`
      service: web
      rollback: true
      files:
        - {src: files/compose, dest: docker-compose.yml}
        - {src: files/runbook.md, dest: runbooks/platform.md}
`)
	// The box as the last hand deploy left it.
	fixtureWrite(t, filepath.Join(f.dir, ".env"), "APP_IMAGE=ghcr.io/o/job:"+f.commits[0]+"\n")
	fixtureWrite(t, filepath.Join(f.dir, "docker-compose.yml"), composeDeployFile)
	for _, d := range []string{"images", "remote"} {
		if err := os.MkdirAll(f.docker(d), 0o700); err != nil {
			t.Fatal(err)
		}
	}
	fixtureWrite(t, f.docker("images/ghcr.io_o_job_"+f.commits[0]), imageRunning+"\n")
	fixtureWrite(t, f.docker("remote/ghcr.io_o_job_"+f.commits[1]), imageTip+"\n")
	fixtureWrite(t, f.docker("label-"+imageRunning), f.commits[0]+"\n")
	fixtureWrite(t, f.docker("label-"+imageTip), f.commits[1]+"\n")
	fixtureWrite(t, f.docker("running"), imageRunning+"\n")
	fixtureWrite(t, f.docker("ref"), "ghcr.io/o/job:"+f.commits[0]+"\n")

	f.ctx = &Context{
		Cfg: &config.Config{RegistryPath: f.reg}, Out: f.out, Err: f.out, Resolver: secrets.Default(),
		HealthWithin: 100 * time.Millisecond, HealthEvery: 10 * time.Millisecond,
	}
	return f
}

func (f *composeDeployFixture) docker(name string) string {
	return filepath.Join(os.Getenv("HOME"), "docker", name)
}

// running is the image the container runs and the ref it runs as.
func (f *composeDeployFixture) running(t *testing.T) string {
	t.Helper()
	return strings.TrimSpace(fixtureRead(t, f.docker("running"))) + " " + strings.TrimSpace(fixtureRead(t, f.docker("ref")))
}

func (f *composeDeployFixture) run(t *testing.T, expected string, flags ...string) (restartReceipt, error) {
	t.Helper()
	var out bytes.Buffer
	c := *f.ctx
	c.JSON, c.Out, c.reg = true, &out, nil
	err := runDeployService(&c, append([]string{"proj", "prod", "job", expected, guardAction}, flags...))
	var r restartReceipt
	if out.Len() > 0 {
		if decode := json.Unmarshal(out.Bytes(), &r); decode != nil {
			t.Fatalf("receipt %q: %v", &out, decode)
		}
	}
	return r, err
}

func (f *composeDeployFixture) setManifest(t *testing.T, old, repl string) {
	t.Helper()
	path := filepath.Join(f.reg, "prod.yaml")
	fixtureWrite(t, path, strings.Replace(fixtureRead(t, path), old, repl, 1))
}

func TestComposeDeployServiceShipsTheTipImageAndUndoesIt(t *testing.T) {
	f := newComposeDeployFixture(t)
	old, tip := f.commits[0], f.commits[1]
	before := f.running(t)
	pinned := "ghcr.io/o/job:" + tip
	r, err := f.run(t, old)
	if err != nil || r.State != "applied" || r.Revision != tip || r.Replaced != old || r.Image != pinned ||
		r.ReplacedImage != imageRunning || r.Unit != "compose:web" || r.DeployID == "" || r.AppliedAt == nil {
		t.Fatalf("apply = %+v, %v\n%s", r, err, f.out)
	}
	if got := f.running(t); got != imageTip+" "+pinned {
		t.Fatalf("runs %s", got)
	}
	compose := fixtureRead(t, filepath.Join(f.dir, "docker-compose.yml"))
	if !strings.Contains(compose, "image: "+pinned+"\n") || fixtureRead(t, filepath.Join(f.dir, "runbooks", "platform.md")) != "runbook\n" {
		t.Fatalf("deploy files: %q", compose)
	}
	if env := fixtureRead(t, filepath.Join(f.dir, ".env")); env != "APP_IMAGE=ghcr.io/o/job:"+old+"\n" {
		t.Fatalf(".env changed to %q", env)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "app.env")); !os.IsNotExist(err) {
		t.Fatalf("app.env was written: %v", err)
	}
	marker := strings.Fields(fixtureRead(t, filepath.Join(os.Getenv("HOME"), ".houseparty", "deploys", "proj.prod.job.marker")))
	if len(marker) != 5 || marker[1] != imageTip || marker[2] != r.DeployID || marker[3] != "passed:compose:web" {
		t.Fatalf("marker = %v", marker)
	}
	if rec := lastRecordIn(t, f.home); !rec.OK || rec.ID != r.DeployID || rec.Revision != tip {
		t.Fatalf("deploy record = %+v", rec)
	}
	records := len(readHistory(t, f.home))
	for _, flags := range [][]string{nil, {"--status"}} {
		again, err := f.run(t, old, flags...)
		if err != nil || again.State != "applied" || !again.AppliedAt.Equal(*r.AppliedAt) || again.Image != pinned {
			t.Fatalf("repeat %v = %+v, %v", flags, again, err)
		}
	}
	if got := len(readHistory(t, f.home)); got != records {
		t.Fatalf("a repeat recorded another deploy: %d records, want %d", got, records)
	}
	for range 2 {
		if r, err = f.run(t, old, "--undo"); err != nil || r.State != "undone" {
			t.Fatalf("undo = %+v, %v\n%s", r, err, f.out)
		}
		if got := f.running(t); got != before {
			t.Fatalf("undone to %s, want %s", got, before)
		}
	}
	if got := fixtureRead(t, filepath.Join(f.dir, "docker-compose.yml")); got != composeDeployFile {
		t.Fatalf("undo left the compose file %q", got)
	}
	if _, err := os.Stat(filepath.Join(f.dir, "runbooks", "platform.md")); !os.IsNotExist(err) {
		t.Fatalf("undo left the file the deploy added: %v", err)
	}
	if rec := lastRecordIn(t, f.home); !rec.OK || rec.Revision != old {
		t.Fatalf("the undo's deploy record = %+v", rec)
	}
}

func lastRecordIn(t *testing.T, home string) history.Record {
	t.Helper()
	recs := readHistory(t, home)
	return recs[len(recs)-1]
}

func TestComposeDeployServiceChangesNothingUnlessTheExpectedRevisionRuns(t *testing.T) {
	f := newComposeDeployFixture(t)
	before := f.running(t)
	r, err := f.run(t, f.commits[1])
	if exitCode(err) != exitSuperseded || r.State != "" || f.running(t) != before {
		t.Fatalf("deploy = %+v, %v", r, err)
	}
	if got := fixtureRead(t, filepath.Join(f.dir, "docker-compose.yml")); got != composeDeployFile {
		t.Fatalf("a refusal wrote %q", got)
	}
	if left, _ := filepath.Glob(filepath.Join(os.Getenv("HOME"), ".houseparty", "deploys", "deploy-*")); len(left) != 0 {
		t.Fatalf("a refusal wrote a receipt: %v", left)
	}
	if recs := readHistory(t, f.home); len(recs) != 0 {
		t.Fatalf("a refusal recorded %+v", recs)
	}
}

func TestComposeDeployServiceThatFailsItsHealthCheckPutsTheImageBack(t *testing.T) {
	f := newComposeDeployFixture(t)
	before := f.running(t)
	fixtureWrite(t, f.docker("sick-"+imageTip), "")
	r, err := f.run(t, f.commits[0])
	if exitCode(err) != ExitRolledBack || r.State != "undone" || f.running(t) != before {
		t.Fatalf("deploy = %+v, %v; runs %s\n%s", r, err, f.running(t), f.out)
	}
	if got := fixtureRead(t, filepath.Join(f.dir, "docker-compose.yml")); got != composeDeployFile {
		t.Fatalf("the compose file is %q", got)
	}
	if rec := lastRecordIn(t, f.home); rec.OK || !strings.Contains(rec.Error, "put back") || !rec.RolledBack || rec.RolledBackTo != imageRunning {
		t.Fatalf("a failed deploy recorded %+v", rec)
	}
}

func TestComposeDeployServiceSaysWhenTheReplacedImageIsUnhealthyToo(t *testing.T) {
	f := newComposeDeployFixture(t)
	before := f.running(t)
	fixtureWrite(t, f.docker("sick-"+imageTip), "")
	fixtureWrite(t, f.docker("sick-"+imageRunning), "")
	r, err := f.run(t, f.commits[0])
	if exitCode(err) != ExitRollbackFailed || r.State != "undone_unhealthy" || f.running(t) != before {
		t.Fatalf("deploy = %+v, %v; runs %s\n%s", r, err, f.running(t), f.out)
	}
	if again, err := f.run(t, f.commits[0], "--status"); err != nil || again.State != "undone_unhealthy" {
		t.Fatalf("status = %+v, %v", again, err)
	}
	if rec := lastRecordIn(t, f.home); rec.OK || !strings.Contains(rec.Error, "fails its health check too") || !rec.RolledBack || rec.RolledBackTo != imageRunning {
		t.Fatalf("record = %+v", rec)
	}
}

func TestComposeDeployServiceUndoToAnUnhealthyImageFails(t *testing.T) {
	f := newComposeDeployFixture(t)
	before := f.running(t)
	if r, err := f.run(t, f.commits[0]); err != nil || r.State != "applied" {
		t.Fatalf("apply = %+v, %v", r, err)
	}
	fixtureWrite(t, f.docker("sick-"+imageRunning), "")
	r, err := f.run(t, f.commits[0], "--undo")
	if exitCode(err) != ExitRollbackFailed || r.State != "undone_unhealthy" || f.running(t) != before {
		t.Fatalf("undo = %+v, %v; runs %s", r, err, f.running(t))
	}
	if rec := lastRecordIn(t, f.home); rec.OK || rec.Error == "" {
		t.Fatalf("the undo recorded %+v", rec)
	}
}

// A migration dependency can pull a new image when the app starts.
func TestComposeDeployServiceRefusesADependencyThatPullsOnUp(t *testing.T) {
	f := newComposeDeployFixture(t)
	before := f.running(t)
	for _, compose := range []string{
		"services:\n  web:\n    image: ${APP_IMAGE:?}\n    depends_on: [migrate]\n  migrate:\n    image: ghcr.io/o/job-migrate:main\n    pull_policy: always\n",
		"services:\n  web:\n    image: ${APP_IMAGE:?}\n    depends_on: {tbot: {condition: service_started}}\n  tbot:\n    image: tbot:1\n    depends_on: [migrate]\n  migrate:\n    image: m:main\n    pull_policy: always\n",
	} {
		fixtureWrite(t, filepath.Join(f.reg, "files", "compose"), compose)
		if _, err := f.run(t, f.commits[0]); exitCode(err) != exitNotGuarded || f.running(t) != before {
			t.Errorf("%q = %v", compose, err)
		}
	}
	fixtureWrite(t, filepath.Join(f.reg, "files", "compose"),
		"services:\n  web:\n    image: ${APP_IMAGE:?}\n    depends_on: [cache]\n  cache:\n    image: redis:7\n  other:\n    image: x:main\n    pull_policy: always\n")
	if r, err := f.run(t, f.commits[0]); err != nil || r.State != "applied" {
		t.Errorf("a dependency that does not pull = %+v, %v", r, err)
	}
}

func TestComposeMigrationsMarkAsksGitHub(t *testing.T) {
	svc := &registry.Service{Source: &registry.Source{Repo: "https://github.com/o/job"},
		Deploy: &registry.Deploy{Method: "compose", Migrations: &registry.Migrations{Globs: []string{"db/*"}}}}
	ctx := &Context{ChangedFiles: func(repo, base, head string) ([]string, error) {
		if repo != "o/job" || base != "old" || head != "new" {
			t.Fatalf("compare %s %s...%s", repo, base, head)
		}
		return []string{"app/main.go"}, nil
	}}
	if got := ctx.composeMigrationsMark(svc, "old", "new"); got != migrationsUnchanged {
		t.Errorf("app change = %s", got)
	}
	svc.Deploy.Migrations.Globs = []string{"app/*"}
	if got := ctx.composeMigrationsMark(svc, "old", "new"); got != migrationsChanged {
		t.Errorf("migration change = %s", got)
	}
	svc.Deploy.Migrations = nil
	if got := ctx.composeMigrationsMark(svc, "old", "new"); got != migrationsUnknown {
		t.Errorf("no deploy.migrations = %s", got)
	}
}

func TestComposeDeployServiceGuardAppliesThenUndoesUnderOneLock(t *testing.T) {
	f := newComposeDeployFixture(t)
	before := f.running(t)
	input, client := restartTestPipe(t)
	replies, output := restartTestPipe(t)
	ctx := *f.ctx
	ctx.JSON, ctx.In, ctx.Out, ctx.Err, ctx.reg = true, input, output, io.Discard, nil
	done := make(chan error, 1)
	go func() {
		defer output.Close()
		done <- runDeployService(&ctx, []string{"proj", "prod", "job", f.commits[0], guardAction, "--guard", "--expect-unit", "compose:web"})
	}()
	read := json.NewDecoder(replies)
	for _, step := range [][2]string{{"", "ready"}, {"check", "ready"}, {"apply", "applied"}, {"check", "ready"}, {"undo", "undone"}} {
		if step[0] != "" {
			if _, err := io.WriteString(client, step[0]+"\n"); err != nil {
				t.Fatal(err)
			}
		}
		var r restartReceipt
		if err := read.Decode(&r); err != nil || r.State != step[1] || r.Revision != f.commits[1] || r.ReplacedImage != imageRunning {
			t.Fatalf("%s = %+v, %v, want %s", step[0], r, err, step[1])
		}
		assertCanonicalLock(t, filepath.Join(os.Getenv("HOME"), ".houseparty", "deploys"), true)
		if step[0] == "apply" && !strings.HasPrefix(f.running(t), imageTip) {
			t.Fatalf("apply runs %s", f.running(t))
		}
	}
	if _, err := io.WriteString(client, "release\n"); err != nil {
		t.Fatal(err)
	}
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if got := f.running(t); got != before {
		t.Fatalf("undone to %s, want %s", got, before)
	}
}

func TestComposeDeployServiceRefusals(t *testing.T) {
	f := newComposeDeployFixture(t)
	before := f.running(t)
	for _, edit := range [][2]string{
		{"      rollback: true\n", ""},
		{"      service: web\n", ""},
		{"      service: web\n", "      service: web\n      migrate: migrate\n"},
	} {
		manifest := fixtureRead(t, filepath.Join(f.reg, "prod.yaml"))
		f.setManifest(t, edit[0], edit[1])
		if _, err := f.run(t, f.commits[0]); exitCode(err) != exitNotGuarded || f.running(t) != before {
			t.Errorf("%q -> %q = %v", edit[0], edit[1], err)
		}
		fixtureWrite(t, filepath.Join(f.reg, "prod.yaml"), manifest)
	}
	// A compose file that names its image outright has nothing to pin.
	fixtureWrite(t, filepath.Join(f.reg, "files", "compose"), "services:\n  web:\n    image: ghcr.io/o/job:main\n")
	if _, err := f.run(t, f.commits[0]); exitCode(err) != exitNotGuarded || f.running(t) != before {
		t.Errorf("a literal image = %v", err)
	}
	if _, err := f.run(t, f.commits[0][:12]); err == nil || !strings.Contains(err.Error(), "full commit") {
		t.Errorf("short revision = %v", err)
	}
}

func TestPinnedImageKeepsTheTagForm(t *testing.T) {
	old, tip := strings.Repeat("a", 40), strings.Repeat("b", 40)
	for ref, want := range map[string]string{
		"ghcr.io/o/job:" + old:               "ghcr.io/o/job:" + tip,
		"ghcr.io/o/job:sha-" + old[:7]:       "ghcr.io/o/job:sha-" + tip[:7],
		"registry:5000/job:" + old[:12]:      "registry:5000/job:" + tip[:12],
		"ghcr.io/o/job:" + old + "@sha256:1": "ghcr.io/o/job:" + tip,
	} {
		if got, err := pinnedImage(ref, old, tip); err != nil || got != want {
			t.Errorf("pinnedImage(%s) = %s, %v, want %s", ref, got, err, want)
		}
	}
	for _, ref := range []string{"ghcr.io/o/job:main", "ghcr.io/o/job", "ghcr.io/o/job:" + tip} {
		if _, err := pinnedImage(ref, old, tip); err == nil {
			t.Errorf("pinnedImage(%s) accepted", ref)
		}
	}
}
