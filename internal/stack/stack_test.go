package stack

import (
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/registry"
)

func TestBuiltinStandardWebLoads(t *testing.T) {
	names := List("")
	found := false
	for _, n := range names {
		if n == "standard-web" {
			found = true
		}
	}
	if !found {
		t.Fatalf("standard-web not in builtin list: %v", names)
	}
	if _, err := Load("standard-web", ""); err != nil {
		t.Fatalf("load: %v", err)
	}
}

func TestRenderSubstitutes(t *testing.T) {
	st, err := Load("standard-web", "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := st.Render(Vars{
		Project: "acme", Env: "prod", Hostname: "acme-prod-web",
		TSAuthKey: "tskey-abc", TSTags: "tag:acme,tag:prod",
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.Bootstrap, "${project}") || strings.Contains(r.Bootstrap, "${tsauthkey}") {
		t.Fatal("bootstrap still contains unsubstituted placeholders")
	}
	if !strings.Contains(r.Bootstrap, "tskey-abc") {
		t.Fatal("auth key not substituted")
	}
	if r.Env.Project != "acme" || r.Env.Env != "prod" || r.Env.Stack != "standard-web" {
		t.Fatalf("env = %+v", r.Env)
	}
	// Scaffolded services should point at the new host and carry rendered tags.
	web := r.Env.Find("web")
	if web == nil || web.Host != "acme-prod-web" {
		t.Fatalf("web service = %+v", web)
	}
	for _, tag := range web.Tags {
		if strings.Contains(tag, "${") {
			t.Fatalf("tag not substituted: %q", tag)
		}
	}
	if web.Deploy == nil || web.Deploy.Path != "/srv/acme" {
		t.Fatalf("deploy path not substituted: %+v", web.Deploy)
	}
	if web.Deploy.Method != "compose" {
		t.Fatalf("web should ship via compose, got %q", web.Deploy.Method)
	}
}

// The scaffolded manifest is what a user's registry starts from, so it has to
// pass the same validation `houseparty validate` runs in CI.
func TestRenderedManifestValidates(t *testing.T) {
	st, _ := Load("standard-web", "")
	r, err := st.Render(Vars{Project: "acme", Env: "prod", Hostname: "acme-prod-web"})
	if err != nil {
		t.Fatal(err)
	}
	if err := r.Env.Validate(); err != nil {
		t.Fatalf("scaffolded manifest is invalid: %v", err)
	}
}

func TestRenderComposeIsItsOwnArtifact(t *testing.T) {
	st, err := Load("standard-web", "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := st.Render(Vars{Project: "acme", Env: "prod", Hostname: "acme-prod-web"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Compose == "" {
		t.Fatal("standard-web should render a compose file")
	}
	if strings.Contains(r.Compose, "${project}") || strings.Contains(r.Compose, "${env}") {
		t.Fatalf("compose still contains stack placeholders:\n%s", r.Compose)
	}
	if !strings.Contains(r.Compose, "POSTGRES_DB: acme_prod") {
		t.Fatalf("compose not substituted:\n%s", r.Compose)
	}
	// A ${...} that is not a stack placeholder belongs to compose's own
	// interpolation and must survive rendering untouched.
	if !strings.Contains(r.Compose, "${POSTGRES_PASSWORD") {
		t.Fatalf("compose-level interpolation was eaten:\n%s", r.Compose)
	}
	// The same compose file must land in the bootstrap, with no marker left.
	if strings.Contains(r.Bootstrap, "${compose}") {
		t.Fatal("bootstrap still contains the ${compose} marker")
	}
	if !strings.Contains(r.Bootstrap, "POSTGRES_DB: acme_prod") {
		t.Fatalf("compose not spliced into bootstrap:\n%s", r.Bootstrap)
	}
	// Compose services deploy through the compose method, targeting one container.
	db := r.Env.Find("db")
	if db == nil || db.Deploy == nil || db.Deploy.Method != "compose" || db.Deploy.Service != "db" {
		t.Fatalf("db deploy = %+v", db.Deploy)
	}
	if db.Deploy.Path != "/srv/acme" {
		t.Fatalf("db deploy path not substituted: %q", db.Deploy.Path)
	}
}

func TestSpliceComposeReindents(t *testing.T) {
	got := spliceCompose("  cat <<'C'\n    ${compose}\n  C\n", "services:\n  db:\n    image: postgres:16\n")
	want := "  cat <<'C'\n    services:\n      db:\n        image: postgres:16\n  C\n"
	if got != want {
		t.Fatalf("compose not re-indented to the placeholder column:\ngot:\n%s\nwant:\n%s", got, want)
	}
}

func TestRenderRequiresProjectEnv(t *testing.T) {
	st, _ := Load("standard-web", "")
	if _, err := st.Render(Vars{Project: "x"}); err == nil {
		t.Fatal("expected error when env missing")
	}
}

func TestUnknownStack(t *testing.T) {
	if _, err := Load("does-not-exist", ""); err == nil {
		t.Fatal("expected error for unknown stack")
	}
}
