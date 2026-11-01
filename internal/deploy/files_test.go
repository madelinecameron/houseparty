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
