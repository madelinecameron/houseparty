package deploy

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
	"text/template"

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
		if !strings.Contains(cmd, `docker rmi ${refs:-"$id"}`) || !strings.Contains(cmd, "tail -n +4") {
			t.Errorf("want a plain rmi by tags or id after the 3 newest:\n%s", cmd)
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
		"ghcr.io/example-org/dashboard:main":          "ghcr.io/example-org/dashboard",
		"ghcr.io/example-org/dashboard@sha256:abc":    "ghcr.io/example-org/dashboard",
		"ghcr.io/example-org/dashboard:v1@sha256:abc": "ghcr.io/example-org/dashboard",
		"registry.local:5000/app":                     "registry.local:5000/app",
		"postgres":                                    "postgres",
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

// Docker runs a format on the image's raw JSON with missingkey=error, and
// leaves empty fields out of that JSON.
func TestImageKeyReadsImagesWithMissingFields(t *testing.T) {
	const source = `"Labels":{"org.opencontainers.image.source":"https://github.com/acme/app"}`
	tmpl := template.Must(template.New("").Option("missingkey=error").Funcs(template.FuncMap{
		"json": func(v any) (string, error) { b, err := json.Marshal(v); return string(b), err },
	}).Parse(imageKey))
	for name, tc := range map[string]struct{ image, want string }{
		"all fields":      {`{"Config":{` + source + `,"Entrypoint":["app"],"Cmd":["serve"]}}`, `https://github.com/acme/app|["app"]|["serve"]`},
		"no command":      {`{"Config":{` + source + `,"Entrypoint":["app"]}}`, `https://github.com/acme/app|["app"]|null`},
		"no entrypoint":   {`{"Config":{` + source + `,"Cmd":["serve"]}}`, `https://github.com/acme/app|null|["serve"]`},
		"no labels":       {`{"Config":{"Cmd":["sh"]}}`, `|null|["sh"]`},
		"no source label": {`{"Config":{"Labels":{"a":"b"},"Cmd":["sh"]}}`, `|null|["sh"]`},
		"no config":       {`{"Id":"sha256:abc"}`, ``},
	} {
		var image map[string]any
		if err := json.Unmarshal([]byte(tc.image), &image); err != nil {
			t.Fatal(err)
		}
		var got strings.Builder
		if err := tmpl.Execute(&got, image); err != nil {
			t.Errorf("%s: %v", name, err)
		} else if got.String() != tc.want {
			t.Errorf("%s: key %q, want %q", name, got.String(), tc.want)
		}
	}
}

func TestRepoTagsReadsImagesWithoutTags(t *testing.T) {
	tmpl := template.Must(template.New("").Option("missingkey=error").Parse(repoTags))
	for image, want := range map[string]string{
		`{"RepoTags":["ghcr.io/a/app:v1","ghcr.io/b/app:v1"]}`: "ghcr.io/a/app:v1\nghcr.io/b/app:v1\n",
		`{"RepoTags":[]}`:     "",
		`{"Id":"sha256:abc"}`: "",
	} {
		var m map[string]any
		if err := json.Unmarshal([]byte(image), &m); err != nil {
			t.Fatal(err)
		}
		var got strings.Builder
		if err := tmpl.Execute(&got, m); err != nil {
			t.Errorf("%s: %v", image, err)
		} else if got.String() != want {
			t.Errorf("%s: tags %q, want %q", image, got.String(), want)
		}
	}
}

func TestImagesRemoved(t *testing.T) {
	got := ImagesRemoved("ghcr.io/a/app 9\nghcr.io/a/db 0\n")
	if len(got) != 1 || got["ghcr.io/a/app"] != 9 {
		t.Errorf("ImagesRemoved = %v", got)
	}
}
