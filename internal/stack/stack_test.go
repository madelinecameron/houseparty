package stack

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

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

// The stack publishes 443 and mounts caddy_data, Caddy's certificate store.
// Both were dead weight while the Caddyfile was a bare ":80" site: Caddy only
// provisions a certificate for a site block that names a host, so the stack
// advertised auto-TLS it never set up. The address now comes from the box's
// .env, so turning TLS on is one line there rather than a re-render.
func TestStandardWebCaddyAddressIsConfigurable(t *testing.T) {
	st, err := Load("standard-web", "")
	if err != nil {
		t.Fatalf("Load: %v", err)
	}
	r, err := st.Render(Vars{Project: "p", Env: "dev", Hostname: "p-dev-web"})
	if err != nil {
		t.Fatalf("Render: %v", err)
	}

	if strings.Contains(r.Bootstrap, "\n  :80 {") {
		t.Error("the Caddyfile still hard-codes :80, so a hostname can never be served")
	}
	if !strings.Contains(r.Bootstrap, "{$SITE_ADDRESS} {") {
		t.Error("the Caddyfile should take its site address from the environment")
	}
	// The default has to be written, or Caddy gets an empty address and fails
	// to start on a box nobody has configured a domain for.
	if !strings.Contains(r.Bootstrap, "SITE_ADDRESS=:80") {
		t.Error("the bootstrap must seed SITE_ADDRESS so a fresh box serves plain HTTP")
	}
	if !strings.Contains(r.Compose, "SITE_ADDRESS: ${SITE_ADDRESS:-:80}") {
		t.Error("compose must pass SITE_ADDRESS into the caddy container, with a default")
	}
	// 443 and the cert store only make sense once a hostname can reach Caddy.
	if !strings.Contains(r.Compose, "443:443") || !strings.Contains(r.Compose, "caddy_data:/data") {
		t.Error("443 and caddy_data should still be present — they are what TLS uses")
	}
}

// deploy writes a service's secrets to app.env; the app container has to read
// it, and a box nobody has deployed to yet has no app.env and must still start.
func TestStandardWebAppReadsOptionalAppEnv(t *testing.T) {
	st, err := Load("standard-web", "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := st.Render(Vars{Project: "p", Env: "prod", Hostname: "p-prod-web"})
	if err != nil {
		t.Fatal(err)
	}
	var compose struct {
		Services map[string]struct {
			EnvFile []struct {
				Path     string `yaml:"path"`
				Required *bool  `yaml:"required"`
			} `yaml:"env_file"`
		} `yaml:"services"`
	}
	if err := yaml.Unmarshal([]byte(r.Compose), &compose); err != nil {
		t.Fatalf("compose does not parse: %v", err)
	}
	files := compose.Services["app"].EnvFile
	if len(files) != 1 || files[0].Path != "app.env" {
		t.Fatalf("app env_file = %+v, want app.env", files)
	}
	if files[0].Required == nil || *files[0].Required {
		t.Error("app.env must be required: false so an undeployed box still starts")
	}
}
