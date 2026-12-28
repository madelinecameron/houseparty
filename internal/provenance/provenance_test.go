package provenance

import (
	"reflect"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/registry"
)

func TestClassify(t *testing.T) {
	cases := []struct {
		name          string
		deployed, tip string
		want          Drift
	}{
		{"identical full shas", "abc123def4567890", "abc123def4567890", DriftInSync},
		{"short deployed prefixes long tip", "abc123d", "abc123def4567890", DriftInSync},
		{"long tip abbreviates to short deployed", "abc123def4567890", "abc123d", DriftInSync},
		{"case insensitive", "ABC123DEF4567", "abc123def4567", DriftInSync},
		{"different", "abc123def", "999888777aa", DriftDrifted},
		{"too-short common prefix is not a match", "abc12", "abc12", DriftInSync}, // exact equal wins
		{"short non-equal prefix under 7 drifts", "abc1234", "abc1299", DriftDrifted},
		{"empty deployed is unknown", "", "abc123def", DriftUnknown},
		{"empty tip is unknown", "abc123def", "", DriftUnknown},
	}
	for _, c := range cases {
		if got := Classify(c.deployed, c.tip); got != c.want {
			t.Errorf("%s: Classify(%q,%q) = %q, want %q", c.name, c.deployed, c.tip, got, c.want)
		}
	}
}

func TestParseRevision(t *testing.T) {
	cases := map[string]string{
		"abc123def\n":            "abc123def",
		"  abc123def  ":          "abc123def",
		"version: abc123def":     "abc123def", // trailing token wins over a label prefix
		"":                       "",
		"\n\n":                   "",
		"deadbeefcafebabe1234\n": "deadbeefcafebabe1234",
	}
	for raw, want := range cases {
		if got := ParseRevision(raw); got != want {
			t.Errorf("ParseRevision(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestParseLsRemote(t *testing.T) {
	raw := "abc123def4567890\trefs/heads/main\n"
	if got := ParseLsRemote(raw); got != "abc123def4567890" {
		t.Errorf("ParseLsRemote = %q", got)
	}
	if got := ParseLsRemote("\n  \n"); got != "" {
		t.Errorf("blank ls-remote should yield empty, got %q", got)
	}
}

func TestBranchDefaultsToMain(t *testing.T) {
	if Branch(nil) != "main" {
		t.Error("nil source should default to main")
	}
	if Branch(&registry.Source{}) != "main" {
		t.Error("empty branch should default to main")
	}
	if Branch(&registry.Source{Branch: "release"}) != "release" {
		t.Error("explicit branch should win")
	}
}

func TestPlanRead_NoSource(t *testing.T) {
	read, err := PlanRead(&registry.Service{Name: "web"})
	if err != nil || read != nil {
		t.Fatalf("service without source should plan nothing: read=%v err=%v", read, err)
	}
	read, err = PlanRead(&registry.Service{Name: "web", Source: &registry.Source{Repo: "x"}})
	if err != nil || read != nil {
		t.Fatalf("source without revision_from should plan nothing: read=%v err=%v", read, err)
	}
}

func TestPlanRead_UnknownMethod(t *testing.T) {
	svc := &registry.Service{
		Name:    "web",
		Host:    "acme-prod-web",
		Connect: registry.ConnectTailscaleSSH,
		Deploy:  &registry.Deploy{Method: "compose", Path: "/srv/acme"},
		Source:  &registry.Source{Repo: "r", RevisionFrom: "kamal"},
	}
	if _, err := PlanRead(svc); err == nil {
		t.Fatal("kamal was removed; it should no longer plan a revision read")
	}
}

func TestPlanRead_FileDefaultsToDeployPathREVISION(t *testing.T) {
	svc := &registry.Service{
		Name:    "web",
		Connect: registry.ConnectSSH,
		Host:    "box",
		Deploy:  &registry.Deploy{Method: "compose", Path: "/srv/app/"},
		Source:  &registry.Source{Repo: "r", RevisionFrom: registry.RevisionFromFile},
	}
	read, err := PlanRead(svc)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"cat", "/srv/app/REVISION"}
	if !reflect.DeepEqual(read.RemoteCmd, want) {
		t.Errorf("RemoteCmd = %v, want %v", read.RemoteCmd, want)
	}
}

func TestPlanRead_FileExplicitPath(t *testing.T) {
	svc := &registry.Service{
		Name:    "web",
		Connect: registry.ConnectSSH,
		Host:    "box",
		Source:  &registry.Source{Repo: "r", RevisionFrom: registry.RevisionFromFile, RevisionPath: "/etc/app/rev"},
	}
	read, err := PlanRead(svc)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(read.RemoteCmd, []string{"cat", "/etc/app/rev"}) {
		t.Errorf("RemoteCmd = %v", read.RemoteCmd)
	}
}

func TestPlanRead_FileNeedsPathOrDeploy(t *testing.T) {
	svc := &registry.Service{
		Name:    "web",
		Connect: registry.ConnectSSH,
		Host:    "box",
		Source:  &registry.Source{Repo: "r", RevisionFrom: registry.RevisionFromFile},
	}
	if _, err := PlanRead(svc); err == nil {
		t.Fatal("file reader with no path and no deploy.path should error")
	}
}

func TestPlanRead_ImageLabelDefaultsContainerToServiceName(t *testing.T) {
	svc := &registry.Service{
		Name:    "web",
		Connect: registry.ConnectSSH,
		Host:    "box",
		Source:  &registry.Source{Repo: "r", RevisionFrom: registry.RevisionFromImageLabel},
	}
	read, err := PlanRead(svc)
	if err != nil {
		t.Fatal(err)
	}
	// The last shell token is the container; default is the service name.
	joined := read.RemoteCmd[len(read.RemoteCmd)-1]
	if wantSuffix := "'web'"; joined[len(joined)-len(wantSuffix):] != wantSuffix {
		t.Errorf("expected container 'web' in %q", joined)
	}
}

func TestPlanRead_RenderAPI(t *testing.T) {
	svc := &registry.Service{
		Name:       "api",
		Connect:    registry.ConnectProviderAPI,
		ProviderID: "srv-abc",
		Source:     &registry.Source{Repo: "r", RevisionFrom: registry.RevisionFromRenderAPI},
	}
	read, err := PlanRead(svc)
	if err != nil {
		t.Fatal(err)
	}
	if read.RenderID != "srv-abc" || read.RemoteCmd != nil {
		t.Errorf("render-api should set RenderID and no RemoteCmd: %+v", read)
	}
}

func TestPlanRead_RenderAPIFallsBackToDeployService(t *testing.T) {
	svc := &registry.Service{
		Name:    "api",
		Connect: registry.ConnectProviderAPI,
		Deploy:  &registry.Deploy{Method: "render", Service: "srv-xyz"},
		Source:  &registry.Source{Repo: "r", RevisionFrom: registry.RevisionFromRenderAPI},
	}
	read, err := PlanRead(svc)
	if err != nil {
		t.Fatal(err)
	}
	if read.RenderID != "srv-xyz" {
		t.Errorf("RenderID = %q, want srv-xyz", read.RenderID)
	}
}

// A files deploy that unpacks as another user can leave REVISION where the ssh
// user cannot read it, so the read goes through the same sudo.
func TestPlanRead_FileReadsAsRunAs(t *testing.T) {
	svc := &registry.Service{
		Name:    "scripts",
		Connect: registry.ConnectSSH,
		Host:    "vm",
		Deploy:  &registry.Deploy{Method: "files", Path: "/home/bot/scripts", RunAs: "bot"},
		Source:  &registry.Source{Repo: "r", RevisionFrom: registry.RevisionFromFile},
	}
	read, err := PlanRead(svc)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"sudo", "-n", "-u", "bot", "cat", "/home/bot/scripts/REVISION"}
	if !reflect.DeepEqual(read.RemoteCmd, want) {
		t.Errorf("RemoteCmd = %v, want %v", read.RemoteCmd, want)
	}
}

func TestPlanRead_ComposeServiceDefaultsToItsImage(t *testing.T) {
	svc := &registry.Service{
		Name:    "notifications",
		Connect: registry.ConnectSSH,
		Host:    "box",
		Deploy:  &registry.Deploy{Method: "compose", Path: "/srv/notifications", Service: "app"},
		Source:  &registry.Source{Repo: "https://github.com/o/notifications"},
	}
	read, err := PlanRead(svc)
	if err != nil || read == nil {
		t.Fatalf("read = %+v, err = %v", read, err)
	}
	cmd := read.RemoteCmd[len(read.RemoteCmd)-1]
	for _, want := range []string{"cd '/srv/notifications'", "docker compose ps -q 'app'", "org.opencontainers.image.revision", ".Config.Image"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("%q is missing %q", cmd, want)
		}
	}
	if read.Method != registry.RevisionFromImageLabel {
		t.Errorf("method = %q", read.Method)
	}
}

func TestPlanRead_NoDefaultWithoutRepoOrTarget(t *testing.T) {
	for name, svc := range map[string]*registry.Service{
		"no repo": {Name: "web", Connect: registry.ConnectSSH, Host: "box",
			Deploy: &registry.Deploy{Method: "compose", Path: "/srv/app", Service: "app"},
			Source: &registry.Source{Branch: "main"}},
		"whole stack": {Name: "web", Connect: registry.ConnectSSH, Host: "box",
			Deploy: &registry.Deploy{Method: "compose", Path: "/srv/app"},
			Source: &registry.Source{Repo: "r"}},
		"no shell": {Name: "web", Connect: registry.ConnectProviderAPI,
			Deploy: &registry.Deploy{Method: "compose", Path: "/srv/app", Service: "app"},
			Source: &registry.Source{Repo: "r"}},
	} {
		if read, err := PlanRead(svc); read != nil || err != nil {
			t.Errorf("%s: read = %+v, err = %v", name, read, err)
		}
	}
}

func TestPlanRead_ImageLabelPrefersNamedContainer(t *testing.T) {
	svc := &registry.Service{
		Name:    "promptwatch",
		Connect: registry.ConnectSSH,
		Host:    "box",
		Deploy:  &registry.Deploy{Method: "compose", Path: "/srv/pw", Service: "pw"},
		Source:  &registry.Source{Repo: "r", RevisionFrom: registry.RevisionFromImageLabel, Container: "promptwatch"},
	}
	read, err := PlanRead(svc)
	if err != nil {
		t.Fatal(err)
	}
	cmd := read.RemoteCmd[len(read.RemoteCmd)-1]
	if strings.Contains(cmd, "compose") || !strings.HasSuffix(cmd, "'promptwatch'") {
		t.Errorf("cmd = %q", cmd)
	}
}

func TestParseImageRevision(t *testing.T) {
	for raw, want := range map[string]string{
		"abc1234def000000000000000000000000000000 ghcr.io/o/notifications:sha-abc1234\n": "abc1234def000000000000000000000000000000",
		" ghcr.io/o/notifications:sha-abc1234\n":                                         "abc1234",
		" ghcr.io/o/notifications:ABC1234":                                               "abc1234",
		"<no value> ghcr.io/o/notifications:sha-abc1234":                                 "abc1234",
		" ghcr.io/o/notifications:latest":                                                "",
		" registry:5000/notifications":                                                   "",
		"":                                                                               "",
		"v1.2.3 ghcr.io/o/notifications:sha-abc1234":                                     "abc1234",
		"abc1234def ghcr.io/o/notifications:latest":                                      "abc1234def",
	} {
		if got := ParseImageRevision(raw); got != want {
			t.Errorf("ParseImageRevision(%q) = %q, want %q", raw, got, want)
		}
	}
}

func TestReadParseByMethod(t *testing.T) {
	image := &Read{Method: registry.RevisionFromImageLabel}
	if got := image.Parse(" ghcr.io/o/app:sha-abcdef1"); got != "abcdef1" {
		t.Errorf("image parse = %q", got)
	}
	file := &Read{Method: registry.RevisionFromFile}
	if got := file.Parse("abcdef1\n"); got != "abcdef1" {
		t.Errorf("file parse = %q", got)
	}
}

func TestPlanRead_FilesDeployDefaultsToREVISION(t *testing.T) {
	svc := &registry.Service{
		Name:    "mirror",
		Connect: registry.ConnectSSH,
		Host:    "box",
		Deploy:  &registry.Deploy{Method: "files", Path: "/srv/mirror", Checkout: "/src"},
		Source:  &registry.Source{Repo: "r"},
	}
	read, err := PlanRead(svc)
	if err != nil {
		t.Fatal(err)
	}
	if read == nil || read.Method != registry.RevisionFromFile {
		t.Fatalf("read = %+v, want a file read", read)
	}
	if want := []string{"cat", "/srv/mirror/REVISION"}; !reflect.DeepEqual(read.RemoteCmd, want) {
		t.Errorf("RemoteCmd = %v, want %v", read.RemoteCmd, want)
	}
}
