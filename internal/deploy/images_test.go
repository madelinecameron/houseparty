package deploy

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/registry"
)

func TestImageCleanupNeverPrunesForcesOrTouchesVolumes(t *testing.T) {
	for _, service := range []string{"app", ""} {
		svc := &registry.Service{Name: "web", Host: "box", Deploy: &registry.Deploy{Method: "compose", Path: "/srv/web", Service: service}}
		p, err := BuildImageCleanup(svc, 3)
		if err != nil {
			t.Fatal(err)
		}
		cmd := p.Argv[len(p.Argv)-1]
		for _, bad := range []string{"prune", "volume", "rmi -f", "rmi --force", "--force"} {
			if strings.Contains(cmd, bad) {
				t.Errorf("service %q: the clean-up has %q:\n%s", service, bad, cmd)
			}
		}
		if !strings.Contains(cmd, `docker rmi "$id"`) || !strings.Contains(cmd, "tail -n +4") {
			t.Errorf("want a plain rmi by id after the 3 newest:\n%s", cmd)
		}
	}
}

func TestImageCleanupOnlyForCompose(t *testing.T) {
	svc := &registry.Service{Name: "web", Deploy: &registry.Deploy{Method: "files", Path: "/srv/web"}}
	if _, err := BuildImageCleanup(svc, 3); err == nil {
		t.Error("a files deploy has no images to clean up")
	}
}

func TestImageCleanupRepository(t *testing.T) {
	for ref, want := range map[string]string{
		"ghcr.io/example-org/ops:main":          "ghcr.io/example-org/ops",
		"ghcr.io/example-org/ops@sha256:abc":    "ghcr.io/example-org/ops",
		"ghcr.io/example-org/ops:v1@sha256:abc": "ghcr.io/example-org/ops",
		"registry.local:5000/app":               "registry.local:5000/app",
		"postgres":                              "postgres",
	} {
		out, err := exec.Command("sh", "-c", `echo "$1" | `+repositoryOfRef, "sh", ref).Output()
		if err != nil {
			t.Fatal(err)
		}
		if got := strings.TrimSpace(string(out)); got != want {
			t.Errorf("%s: repository %q, want %q", ref, got, want)
		}
	}
}

func TestImagesRemoved(t *testing.T) {
	got := ImagesRemoved("ghcr.io/a/app 9\nghcr.io/a/db 0\n")
	if len(got) != 1 || got["ghcr.io/a/app"] != 9 {
		t.Errorf("ImagesRemoved = %v", got)
	}
}
