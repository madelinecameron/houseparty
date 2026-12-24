package deploy

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/registry"
)

func filesService(dest, runAs, after string) *registry.Service {
	return &registry.Service{
		Name: "scripts", Host: "vm", Connect: registry.ConnectSSH,
		Source: &registry.Source{Branch: "trunk"},
		Deploy: &registry.Deploy{
			Method: "files", Checkout: "/src/scripts", Path: dest,
			Paths: []string{":(glob)*.py", "lib"}, RunAs: runAs, After: after,
		},
	}
}

func TestFilesPlan(t *testing.T) {
	p, err := Build(filesService("/home/bot/scripts", "bot", "python3 sync.py"))
	if err != nil {
		t.Fatal(err)
	}
	if p.Remote == nil || p.Dir != "" {
		t.Fatalf("a files deploy runs on the box with no cd: remote=%v dir=%q", p.Remote, p.Dir)
	}
	if a := p.Archive; a == nil || a.Ref() != "origin/trunk" || a.Checkout != "/src/scripts" {
		t.Fatalf("archive = %+v", p.Archive)
	}
	cmd := p.Argv[2]
	for _, want := range []string{"sudo -n -u 'bot' -H sh -c", "sudo -n -u 'bot' -H sh -lc", "python3 sync.py"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command lacks %q:\n%s", want, cmd)
		}
	}
	if !p.HasStdin() {
		t.Fatal("a files deploy reads its archive from stdin")
	}
}

func TestFilesPlanExpandsHomeInCheckout(t *testing.T) {
	t.Setenv("HOME", "/home/dev")
	for checkout, want := range map[string]string{
		"~/code/scripts":  "/home/dev/code/scripts",
		"/src/~/scripts":  "/src/~/scripts",
		"~other/scripts":  "~other/scripts",
		"/Users/dev/code": "/Users/dev/code",
	} {
		svc := filesService("/x", "", "")
		svc.Deploy.Checkout = checkout
		p, err := Build(svc)
		if err != nil {
			t.Fatal(err)
		}
		if p.Archive.Checkout != want {
			t.Errorf("checkout %q = %q, want %q", checkout, p.Archive.Checkout, want)
		}
	}
}

func TestFilesPlanNeedsHomeToExpandCheckout(t *testing.T) {
	t.Setenv("HOME", "")
	svc := filesService("/x", "", "")
	svc.Deploy.Checkout = "~/code/scripts"
	if _, err := Build(svc); err == nil {
		t.Fatal("expected an error without a home directory")
	}
}

func TestFilesPlanNeedsCheckoutAndPath(t *testing.T) {
	svc := filesService("/x", "", "")
	svc.Deploy.Checkout = ""
	if _, err := Build(svc); err == nil {
		t.Fatal("expected an error without a checkout")
	}
}

func TestRenderStdinNeedsAFetchedArchive(t *testing.T) {
	p, _ := Build(filesService("/x", "", ""))
	if _, err := p.RenderStdin(nil, os.ReadFile); err == nil {
		t.Fatal("an unfetched archive must not render")
	}
}

func git(t *testing.T, dir string, args ...string) string {
	t.Helper()
	c := exec.Command("git", append([]string{"-C", dir}, args...)...)
	c.Env = append(os.Environ(),
		"GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t",
		"GIT_CONFIG_GLOBAL=/dev/null", "GIT_CONFIG_SYSTEM=/dev/null")
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("git %v: %v\n%s", args, err, out)
	}
	return strings.TrimSpace(string(out))
}

func write(t *testing.T, path, body string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func runGitForTest(dir string, args ...string) ([]byte, error) {
	return exec.Command("git", append([]string{"-C", dir}, args...)...).Output()
}

// A clone whose origin has a newer commit than its working tree, with local
// edits: the deploy must ship origin's tip and only the listed paths.
func TestFilesDeployShipsOriginTipEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	origin, clone, dest := filepath.Join(root, "origin"), filepath.Join(root, "clone"), filepath.Join(root, "dest")
	git(t, root, "init", "-q", "-b", "trunk", origin)
	write(t, filepath.Join(origin, "job.py"), "v1\n")
	write(t, filepath.Join(origin, "lib", "util.py"), "util\n")
	write(t, filepath.Join(origin, "tests", "test_job.py"), "test\n")
	git(t, origin, "add", ".")
	git(t, origin, "commit", "-q", "-m", "one")
	git(t, root, "clone", "-q", origin, clone)
	write(t, filepath.Join(origin, "job.py"), "v2\n")
	git(t, origin, "commit", "-q", "-am", "two")
	tip := git(t, origin, "rev-parse", "HEAD")
	write(t, filepath.Join(clone, "job.py"), "local edit\n")

	svc := filesService(dest, "", "cat job.py > after.txt")
	svc.Deploy.Checkout = clone
	p, err := Build(svc)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Archive.Fetch(runGitForTest); err != nil {
		t.Fatal(err)
	}
	stdin, err := p.RenderStdin(nil, os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(p.Argv[0], p.Argv[1:]...)
	c.Env = append(os.Environ(), "TMPDIR="+t.TempDir())
	c.Stdin = bytes.NewReader(stdin)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("remote script: %v\n%s", err, out)
	}

	read := func(name string) string {
		b, err := os.ReadFile(filepath.Join(dest, name))
		if err != nil {
			t.Fatal(err)
		}
		return string(b)
	}
	if got := read("job.py"); got != "v2\n" {
		t.Errorf("job.py = %q, want origin's tip", got)
	}
	if got := read("lib/util.py"); got != "util\n" {
		t.Errorf("lib/util.py = %q", got)
	}
	if _, err := os.Stat(filepath.Join(dest, "tests")); !os.IsNotExist(err) {
		t.Errorf("tests/ is not in paths and must not ship: %v", err)
	}
	if got := read("REVISION"); got != tip+"\n" {
		t.Errorf("REVISION = %q, want %q", got, tip)
	}
	if got := read("after.txt"); got != "v2\n" {
		t.Errorf("after ran with %q, want it to run in dest after the unpack", got)
	}
}

// pinnedClone makes an origin with commits one and two on trunk and a third
// on a side branch, and a clone of it taken at one. It returns the clone and
// the three commits.
func pinnedClone(t *testing.T, root string) (clone, one, two, side string) {
	t.Helper()
	origin := filepath.Join(root, "origin")
	clone = filepath.Join(root, "clone")
	git(t, root, "init", "-q", "-b", "trunk", origin)
	write(t, filepath.Join(origin, "job.py"), "v1\n")
	git(t, origin, "add", ".")
	git(t, origin, "commit", "-q", "-m", "one")
	one = git(t, origin, "rev-parse", "HEAD")
	git(t, root, "clone", "-q", origin, clone)
	write(t, filepath.Join(origin, "job.py"), "v2\n")
	git(t, origin, "commit", "-q", "-am", "two")
	two = git(t, origin, "rev-parse", "HEAD")
	write(t, filepath.Join(origin, "job.py"), "v3\n")
	git(t, origin, "commit", "-q", "-am", "three")
	git(t, origin, "checkout", "-q", "-b", "side", one)
	write(t, filepath.Join(origin, "job.py"), "side\n")
	git(t, origin, "commit", "-q", "-am", "side")
	side = git(t, origin, "rev-parse", "HEAD")
	git(t, origin, "checkout", "-q", "trunk")
	return clone, one, two, side
}

// A pin behind the branch tip ships that commit, and writes it to REVISION,
// even though the clone has not fetched it yet.
func TestFilesDeployShipsThePinnedRevision(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	clone, _, two, _ := pinnedClone(t, root)
	dest := filepath.Join(root, "dest")
	svc := filesService(dest, "", "")
	svc.Deploy.Checkout = clone
	svc.Deploy.Paths = nil
	svc.Source.Revision = two
	p, err := Build(svc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.Note, two[:12]+" from origin/trunk") {
		t.Errorf("note = %q, want it to name the pin", p.Note)
	}
	if err := p.Archive.Fetch(runGitForTest); err != nil {
		t.Fatal(err)
	}
	if p.Archive.Rev != two {
		t.Fatalf("Rev = %s, want the pin %s", p.Archive.Rev, two)
	}
	stdin, err := p.RenderStdin(nil, os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(p.Argv[0], p.Argv[1:]...)
	c.Env = append(os.Environ(), "TMPDIR="+t.TempDir())
	c.Stdin = bytes.NewReader(stdin)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("remote script: %v\n%s", err, out)
	}
	for name, want := range map[string]string{"job.py": "v2\n", "REVISION": two + "\n"} {
		if b, err := os.ReadFile(filepath.Join(dest, name)); err != nil || string(b) != want {
			t.Errorf("%s = %q (%v), want %q", name, b, err, want)
		}
	}
}

// A pin that is not on the branch is refused by Fetch, which runs before the
// deploy touches the box, so nothing is archived to send.
func TestFilesDeployRefusesAPinOffTheBranch(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	clone, _, _, side := pinnedClone(t, root)
	git(t, clone, "fetch", "-q", "origin", "side")
	svc := filesService(filepath.Join(root, "dest"), "", "")
	svc.Deploy.Checkout = clone
	svc.Source.Revision = side
	p, err := Build(svc)
	if err != nil {
		t.Fatal(err)
	}
	err = p.Archive.Fetch(runGitForTest)
	if err == nil || !strings.Contains(err.Error(), "is not on origin/trunk") {
		t.Fatalf("err = %v, want the pin refused", err)
	}
	if p.Archive.Tar != nil {
		t.Error("a refused pin must not be archived")
	}
	if _, err := p.RenderStdin(nil, os.ReadFile); err == nil {
		t.Error("a refused pin must leave nothing to send")
	}
}

// A rollback of a pinned service ships what ran before, wherever it is.
func TestFilesRollbackOfAPinnedService(t *testing.T) {
	svc := filesService("/x", "", "")
	svc.Source.Revision = strings.Repeat("a", 40)
	previous := strings.Repeat("b", 40)
	p, err := BuildRollback(svc, previous)
	if err != nil {
		t.Fatal(err)
	}
	if p.Archive.Pin != previous || p.Archive.OnBranch {
		t.Errorf("archive = %+v, want the previous commit with no branch check", p.Archive)
	}
	if !strings.HasPrefix(p.Note, "roll back: unpack "+previous[:12]+" into") {
		t.Errorf("note = %q", p.Note)
	}
}

func TestFilesDeployRejectsAShortTar(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "dest")
	p, _ := Build(filesService(dest, "", ""))
	stdin := []byte("100\nshort")
	c := exec.Command(p.Argv[0], p.Argv[1:]...)
	c.Env = append(os.Environ(), "TMPDIR="+t.TempDir())
	c.Stdin = bytes.NewReader(stdin)
	out, err := c.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "could not unpack") {
		t.Fatalf("want an abort, got err=%v\n%s", err, out)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("nothing should be written: %v", err)
	}
}

func TestFilesPlanWithSecretsAndPrune(t *testing.T) {
	svc := filesService("/home/bot/scripts", "bot", "true")
	svc.Secrets = map[string]string{"TOKEN": "env://TOKEN"}
	svc.Deploy.Prune = []string{"lib", "old dir"}
	p, err := Build(svc)
	if err != nil {
		t.Fatal(err)
	}
	if got := p.AppEnvPath(); got != "/home/bot/scripts/app.env" {
		t.Errorf("AppEnvPath = %q", got)
	}
	if got := p.AppEnvKeys(); len(got) != 1 || got[0] != "TOKEN" {
		t.Errorf("AppEnvKeys = %v", got)
	}
	cmd := p.Argv[2]
	for _, want := range []string{"dd bs=1", `'\''lib'\'' '\''old dir'\''`, "mv -f"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command lacks %q:\n%s", want, cmd)
		}
	}
	if strings.Contains(cmd, "env://TOKEN") {
		t.Error("the command must not carry pointers or values")
	}
}

// app.env goes first and the tar last, because uutils and BSD head read past
// the frame they are asked for. On macOS (BSD head) a frame after the tar
// would be eaten, so running this there is part of the check.
func TestFilesDeployWritesAppEnvAndPrunesEndToEnd(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root := t.TempDir()
	repo, clone, dest := filepath.Join(root, "repo"), filepath.Join(root, "clone"), filepath.Join(root, "dest")
	git(t, root, "init", "-q", "-b", "trunk", repo)
	write(t, filepath.Join(repo, "job.py"), "v1\n")
	write(t, filepath.Join(repo, "lib", "util.py"), "util\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "one")
	git(t, root, "clone", "-q", "-b", "trunk", repo, clone)

	write(t, filepath.Join(dest, "lib", "removed.py"), "stale\n")
	write(t, filepath.Join(dest, "keep", "state.db"), "data\n")
	write(t, filepath.Join(dest, "app.env"), "OLD=1\n")

	svc := filesService(dest, "", `. ./app.env && printf '%s' "$TOKEN" > after.txt`)
	svc.Deploy.Checkout = clone
	svc.Deploy.Prune = []string{"lib"}
	svc.Secrets = map[string]string{"TOKEN": "env://TOKEN"}
	p, err := Build(svc)
	if err != nil {
		t.Fatal(err)
	}
	if err := p.Archive.Fetch(runGitForTest); err != nil {
		t.Fatal(err)
	}
	stdin, err := p.RenderStdin(fakeResolver{"env://TOKEN": `a "quoted" $value`}, os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(p.Argv[0], p.Argv[1:]...)
	c.Env = append(os.Environ(), "TMPDIR="+t.TempDir())
	c.Stdin = bytes.NewReader(stdin)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("remote script: %v\n%s", err, out)
	}

	if _, err := os.Stat(filepath.Join(dest, "lib", "removed.py")); !os.IsNotExist(err) {
		t.Errorf("lib/ is pruned, so removed.py must be gone: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "lib", "util.py")); err != nil {
		t.Errorf("lib/util.py must ship after the prune: %v", err)
	}
	if _, err := os.Stat(filepath.Join(dest, "keep", "state.db")); err != nil {
		t.Errorf("paths outside prune are kept: %v", err)
	}
	fi, err := os.Stat(filepath.Join(dest, "app.env"))
	if err != nil {
		t.Fatal(err)
	}
	if fi.Mode().Perm() != 0o600 {
		t.Errorf("app.env mode = %o, want 0600", fi.Mode().Perm())
	}
	if env, _ := os.ReadFile(filepath.Join(dest, "app.env")); strings.Contains(string(env), "OLD=1") {
		t.Errorf("app.env must be replaced whole:\n%s", env)
	}
	got, err := os.ReadFile(filepath.Join(dest, "after.txt"))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != `a "quoted" $value` {
		t.Errorf("after saw TOKEN = %q", got)
	}
	if left, _ := filepath.Glob(filepath.Join(dest, ".app.env.*")); len(left) > 0 {
		t.Errorf("temp files left behind: %v", left)
	}
}

func TestFilesDeployShortAppEnvChangesNothing(t *testing.T) {
	dest := filepath.Join(t.TempDir(), "dest")
	svc := filesService(dest, "", "")
	svc.Secrets = map[string]string{"TOKEN": "env://TOKEN"}
	p, _ := Build(svc)
	c := exec.Command(p.Argv[0], p.Argv[1:]...)
	c.Env = append(os.Environ(), "TMPDIR="+t.TempDir())
	c.Stdin = bytes.NewReader([]byte("50\nTOKEN="))
	out, err := c.CombinedOutput()
	if err == nil || !strings.Contains(string(out), "could not receive app.env") {
		t.Fatalf("want an abort, got err=%v\n%s", err, out)
	}
	if _, err := os.Stat(dest); !os.IsNotExist(err) {
		t.Fatalf("nothing should be written: %v", err)
	}
}
