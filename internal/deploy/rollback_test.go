package deploy

import (
	"path/filepath"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/registry"
)

const (
	oldCommit = "0123456789abcdef0123456789abcdef01234567"
	oldImage  = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func composeRollbackService() *registry.Service {
	return &registry.Service{
		Name: "web", Host: "box", Connect: registry.ConnectSSH,
		Deploy: &registry.Deploy{Method: "compose", Path: "/srv/p", Service: "app", Rollback: true},
	}
}

func TestPreviousCommand(t *testing.T) {
	files, err := PreviousCommand(filesService("/home/bot/scripts", "bot", ""))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(files, " "); !strings.HasPrefix(got, "sudo -n -u bot sh -c") || !strings.Contains(got, "/home/bot/scripts/REVISION") {
		t.Errorf("files = %q", got)
	}
	compose, err := PreviousCommand(composeRollbackService())
	if err != nil {
		t.Fatal(err)
	}
	if got := compose[2]; !strings.Contains(got, "docker compose ps -q 'app'") || !strings.Contains(got, "{{.Image}}") {
		t.Errorf("compose = %q", got)
	}
}

func TestParsePrevious(t *testing.T) {
	files, compose := filesService("/x", "", ""), composeRollbackService()
	for _, c := range []struct {
		svc     *registry.Service
		in      string
		want    string
		wantErr bool
	}{
		{files, oldCommit + "\n", oldCommit, false},
		{files, "", "", false},
		{files, "main; reboot", "", true},
		{compose, oldImage + "\n", oldImage, false},
		{compose, oldCommit, "", true},
	} {
		got, err := ParsePrevious(c.svc, c.in)
		if got != c.want || (err != nil) != c.wantErr {
			t.Errorf("ParsePrevious(%s, %q) = %q, %v", c.svc.Deploy.Method, c.in, got, err)
		}
	}
}

func TestComposeRollbackTagsThePreviousImage(t *testing.T) {
	p, err := BuildRollback(composeRollbackService(), oldImage)
	if err != nil {
		t.Fatal(err)
	}
	cmd := p.Argv[2]
	for _, want := range []string{"docker compose config --images 'app'", "docker tag '" + oldImage + "' \"$ref\"", "docker compose up -d --pull never 'app'"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command lacks %q:\n%s", want, cmd)
		}
	}
	if !strings.Contains(cmd, `grep -cxF "$ref"`) || !strings.Contains(cmd, "warning: other services") {
		t.Errorf("command must warn when the image ref is shared:\n%s", cmd)
	}
	if p.Dir != "/srv/p" || p.Remote == nil || p.HasStdin() {
		t.Errorf("plan = %+v", p)
	}
}

func TestFilesRollbackShipsThePreviousCommit(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	git(t, root, "init", "-q", "-b", "trunk", repo)
	write(t, filepath.Join(repo, "job.py"), "v1\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "one")
	first := git(t, repo, "rev-parse", "HEAD")
	write(t, filepath.Join(repo, "job.py"), "v2\n")
	git(t, repo, "commit", "-q", "-am", "two")
	clone := filepath.Join(root, "clone")
	git(t, root, "clone", "-q", "-b", "trunk", repo, clone)

	svc := filesService(filepath.Join(root, "dest"), "", "")
	svc.Deploy.Checkout = clone
	svc.Deploy.Paths = nil
	p, err := BuildRollback(svc, first)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.Note, first[:12]) {
		t.Errorf("note = %q", p.Note)
	}
	if err := p.Archive.Fetch(runGitForTest); err != nil {
		t.Fatal(err)
	}
	if p.Archive.Rev != first {
		t.Errorf("Rev = %s, want the pinned %s", p.Archive.Rev, first)
	}
	if _, err := BuildRollback(svc, ""); err == nil {
		t.Error("an empty previous revision must not plan a rollback")
	}
}
