package cli

import (
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/madelinecameron/houseparty/internal/deploy"
	"github.com/madelinecameron/houseparty/internal/registry"
)

func TestShippedRevisionFilesArchive(t *testing.T) {
	plan := &deploy.Plan{Archive: &deploy.Archive{Rev: "abc1234def"}}
	svc := &registry.Service{Source: &registry.Source{Repo: "r"}}
	if got := shippedRevision(svc, plan, runGit); got != "abc1234def" {
		t.Errorf("got %q, want the archive revision", got)
	}
}

func TestShippedRevisionRegistryFiles(t *testing.T) {
	dir := t.TempDir()
	gitIn := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", dir, "-c", "user.name=t", "-c", "user.email=t@example.com"}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v: %s", args, err, out)
		}
	}
	gitIn("init", "-q")
	compose := filepath.Join(dir, "docker-compose.yml")
	if err := os.WriteFile(compose, []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	gitIn("add", ".")
	gitIn("commit", "-q", "-m", "init")
	head, err := runGit(dir, "rev-parse", "HEAD")
	if err != nil {
		t.Fatal(err)
	}
	plan := &deploy.Plan{Files: []deploy.File{{Local: compose, Dest: "docker-compose.yml"}}}

	if got, want := shippedRevision(&registry.Service{}, plan, runGit), string(head[:len(head)-1]); got != want {
		t.Errorf("clean registry files: got %q, want HEAD %q", got, want)
	}
	if got := shippedRevision(&registry.Service{Source: &registry.Source{Repo: "r"}}, plan, runGit); got != "" {
		t.Errorf("a service with a source repo must not get the registry commit, got %q", got)
	}
	if err := os.WriteFile(compose, []byte("services: {x: {}}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := shippedRevision(&registry.Service{}, plan, runGit); got != "" {
		t.Errorf("edited files ship no commit, got %q", got)
	}
}
