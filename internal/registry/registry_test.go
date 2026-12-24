package registry

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/secrets"
)

func writeManifest(t *testing.T, root, rel, body string) {
	t.Helper()
	p := filepath.Join(root, rel)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

const acmeProd = `
project: acme
env: prod
services:
  - name: web
    role: app
    provider: hetzner
    connect: tailscale-ssh
    host: acme-prod-web
    tags: [tag:acme, tag:prod]
  - name: db
    role: postgres
    provider: render
    connect: provider-api
    connection_secret: render-env://srv-x/DATABASE_URL
`

const globexDev = `
project: globex
env: dev
services:
  - name: api
    role: app
    connect: ssh
    host: globex-dev
`

func loadTemp(t *testing.T) *Registry {
	t.Helper()
	root := t.TempDir()
	writeManifest(t, root, "acme/prod.yaml", acmeProd)
	writeManifest(t, root, "globex/dev.yaml", globexDev)
	reg, err := Load(root)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return reg
}

func TestLoadAndProjects(t *testing.T) {
	reg := loadTemp(t)
	if len(reg.Envs) != 2 {
		t.Fatalf("want 2 envs, got %d", len(reg.Envs))
	}
	got := reg.Projects()
	want := []string{"acme", "globex"}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("projects = %v, want %v", got, want)
	}
}

func TestLoadSkipsWorkplaceProtocolsYAML(t *testing.T) {
	root := t.TempDir()
	writeManifest(t, root, "acme/prod.yaml", acmeProd)
	// The shared control-plane file must not be parsed as a service manifest.
	writeManifest(t, root, "workplace-protocols.yaml", "tailnet: t.ts.net\ncloset:\n  host: c\ntoolchain: {}\n")
	reg, err := Load(root)
	if err != nil {
		t.Fatalf("load with control-plane contract present: %v", err)
	}
	if len(reg.Envs) != 1 {
		t.Fatalf("want 1 env (control-plane contract skipped), got %d", len(reg.Envs))
	}
}

func TestLoadReservesWorkplaceProtocolsOnlyAtRoot(t *testing.T) {
	root := t.TempDir()
	writeManifest(t, root, "acme/prod.yaml", acmeProd)
	writeManifest(t, root, "nested/workplace-protocols.yaml", "toolchain: {}\n")

	_, err := Load(root)
	if err == nil || !strings.Contains(err.Error(), "nested/workplace-protocols.yaml") {
		t.Fatalf("err = %v, want nested manifest validation", err)
	}
}

func TestResolveExactPrefixSubsequence(t *testing.T) {
	reg := loadTemp(t)
	cases := []struct {
		p, e, s     string
		wantProject string
		wantEnv     string
		wantService string
		wantErr     bool
	}{
		{"acme", "prod", "", "acme", "prod", "", false},
		{"ac", "prod", "web", "acme", "prod", "web", false}, // prefix
		{"ae", "prod", "", "acme", "prod", "", false},       // subsequence
		{"acme", "prod", "d", "acme", "prod", "db", false},  // service prefix
		{"nope", "prod", "", "", "", "", true},
	}
	for _, c := range cases {
		m, err := reg.Resolve(c.p, c.e, c.s)
		if c.wantErr {
			if err == nil {
				t.Errorf("Resolve(%q,%q,%q): expected error", c.p, c.e, c.s)
			}
			continue
		}
		if err != nil {
			t.Errorf("Resolve(%q,%q,%q): %v", c.p, c.e, c.s, err)
			continue
		}
		if m.Env.Project != c.wantProject || m.Env.Env != c.wantEnv {
			t.Errorf("Resolve(%q,%q,%q) env = %s/%s, want %s/%s", c.p, c.e, c.s, m.Env.Project, m.Env.Env, c.wantProject, c.wantEnv)
		}
		if c.wantService != "" && (m.Service == nil || m.Service.Name != c.wantService) {
			t.Errorf("Resolve(%q,%q,%q) service = %v, want %s", c.p, c.e, c.s, m.Service, c.wantService)
		}
	}
}

func TestResolveAmbiguous(t *testing.T) {
	root := t.TempDir()
	writeManifest(t, root, "app-one/prod.yaml", "project: app-one\nenv: prod\nservices:\n  - {name: web, role: app, connect: ssh, host: h1}\n")
	writeManifest(t, root, "app-two/prod.yaml", "project: app-two\nenv: prod\nservices:\n  - {name: web, role: app, connect: ssh, host: h2}\n")
	reg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	_, err = reg.Resolve("app", "prod", "")
	if _, ok := err.(*AmbiguousError); !ok {
		t.Fatalf("expected AmbiguousError, got %v", err)
	}
}

func TestValidateRejectsRawSecret(t *testing.T) {
	e := &Env{
		Project: "p", Env: "e",
		Services: []*Service{{
			Name: "db", Role: RolePostgres, Connect: ConnectProviderAPI,
			ConnectionSecret: "postgres://user:hunter2@db.example.com:5432/app",
		}},
	}
	if err := e.Validate(); err == nil {
		t.Fatal("expected validation to reject a raw connection string")
	}
}

func envWithSecret(ptr string) *Env {
	return &Env{
		Project: "p", Env: "e",
		Services: []*Service{{
			Name: "db", Role: RolePostgres, Connect: ConnectProviderAPI,
			ConnectionSecret: ptr,
		}},
	}
}

// The validator's accepted schemes are the resolver chain's, so a scheme that
// nothing can resolve is rejected at validation instead of at deploy time.
func TestValidateAcceptsEveryResolvableScheme(t *testing.T) {
	for _, s := range secrets.Schemes() {
		if err := envWithSecret(s + "some/pointer#field").Validate(); err != nil {
			t.Errorf("scheme %q should validate: %v", s, err)
		}
	}
}

func TestValidateRejectsUnresolvableScheme(t *testing.T) {
	// Listed in the old hardcoded allowlist, never implemented: it used to pass
	// validation and then fail at resolve time.
	err := envWithSecret("aws-sm://acct/db-password").Validate()
	if err == nil {
		t.Fatal("expected an unresolvable scheme to be rejected")
	}
	if !strings.Contains(err.Error(), "not a resolvable secret pointer") {
		t.Fatalf("unexpected error: %v", err)
	}
}

// A compose deploy writes each secret's logical name to app.env as an env var,
// so a name the shell or compose could not use is a manifest error.
func TestValidateSecretNamesAreEnvVarNames(t *testing.T) {
	svc := func(name string) *Env {
		return &Env{
			Project: "p", Env: "e",
			Services: []*Service{{
				Name: "web", Role: RoleApp, Connect: ConnectSSH, Host: "box",
				Secrets: map[string]string{name: "vault://secret/p/e#field"},
			}},
		}
	}
	for _, ok := range []string{"DATABASE_URL", "_X", "a1", "Stripe_Key"} {
		if err := svc(ok).Validate(); err != nil {
			t.Errorf("%q should validate: %v", ok, err)
		}
	}
	for _, bad := range []string{"db-url", "1KEY", "API KEY", "A.B", ""} {
		err := svc(bad).Validate()
		if err == nil {
			t.Errorf("%q should be rejected", bad)
			continue
		}
		if !strings.Contains(err.Error(), "must be an environment variable name") {
			t.Errorf("%q: unexpected error: %v", bad, err)
		}
	}
}

func TestValidateRequiresConnect(t *testing.T) {
	e := &Env{Project: "p", Env: "e", Services: []*Service{{Name: "x", Role: RoleApp}}}
	if err := e.Validate(); err == nil {
		t.Fatal("expected error for missing connect")
	}
}

func TestValidateShellNeedsHost(t *testing.T) {
	e := &Env{Project: "p", Env: "e", Services: []*Service{{Name: "x", Role: RoleApp, Connect: ConnectTailscaleSSH}}}
	if err := e.Validate(); err == nil {
		t.Fatal("expected error: tailscale-ssh without host")
	}
}

func TestValidateSourceUnknownRevisionFrom(t *testing.T) {
	e := &Env{Project: "p", Env: "e", Services: []*Service{{
		Name: "web", Role: RoleApp, Connect: ConnectTailscaleSSH, Host: "h",
		Source: &Source{Repo: "r", RevisionFrom: "made-up"},
	}}}
	if err := e.Validate(); err == nil {
		t.Fatal("expected error for unknown revision_from")
	}
}

func TestValidateSourceRenderAPINeedsID(t *testing.T) {
	e := &Env{Project: "p", Env: "e", Services: []*Service{{
		Name: "api", Role: RoleApp, Connect: ConnectProviderAPI,
		Source: &Source{Repo: "r", RevisionFrom: RevisionFromRenderAPI},
	}}}
	if err := e.Validate(); err == nil {
		t.Fatal("expected error: render-api needs provider_id or deploy.service")
	}
}

func TestValidateSourceShellReaderNeedsShell(t *testing.T) {
	e := &Env{Project: "p", Env: "e", Services: []*Service{{
		Name: "db", Role: RolePostgres, Connect: ConnectProviderAPI, Host: "h",
		Source: &Source{Repo: "r", RevisionFrom: RevisionFromImageLabel},
	}}}
	if err := e.Validate(); err == nil {
		t.Fatal("expected error: image-label reader needs a shellable connect method")
	}
}

func TestValidateSourceRejectsKamal(t *testing.T) {
	e := &Env{Project: "p", Env: "e", Services: []*Service{{
		Name: "web", Role: RoleApp, Connect: ConnectTailscaleSSH, Host: "h",
		Source: &Source{Repo: "r", RevisionFrom: "kamal"},
	}}}
	if err := e.Validate(); err == nil {
		t.Fatal("kamal was removed; revision_from=kamal should not validate")
	}
}

func TestValidateSourceValid(t *testing.T) {
	e := &Env{Project: "p", Env: "e", Services: []*Service{{
		Name: "web", Role: RoleApp, Connect: ConnectTailscaleSSH, Host: "h",
		Deploy: &Deploy{Method: "compose", Path: "/srv/app", Service: "app"},
		Source: &Source{Repo: "git@github.com:example-org/app.git", Branch: "main", RevisionFrom: RevisionFromImageLabel},
	}}}
	if err := e.Validate(); err != nil {
		t.Fatalf("valid source should pass: %v", err)
	}
}

func TestValidateSourceRevisionIsAFullCommit(t *testing.T) {
	for rev, ok := range map[string]bool{
		"0123456789abcdef0123456789abcdef01234567": true,
		"0123456789ab": false,
		"main":         false,
	} {
		e := &Env{Project: "p", Env: "e", Services: []*Service{{
			Name: "web", Role: RoleApp, Connect: ConnectTailscaleSSH, Host: "h",
			Source: &Source{Repo: "r", Revision: rev},
		}}}
		if err := e.Validate(); (err == nil) != ok {
			t.Errorf("revision %q: err = %v, want ok=%v", rev, err, ok)
		}
	}
}

func TestDuplicateEnvDetected(t *testing.T) {
	root := t.TempDir()
	writeManifest(t, root, "a/prod.yaml", "project: dup\nenv: prod\nservices:\n  - {name: w, role: app, connect: ssh, host: h}\n")
	writeManifest(t, root, "b/prod.yaml", "project: dup\nenv: prod\nservices:\n  - {name: w, role: app, connect: ssh, host: h}\n")
	_, err := Load(root)
	if err == nil {
		t.Fatal("expected duplicate env error")
	}
}

func TestPrimary(t *testing.T) {
	reg := loadTemp(t)
	m, _ := reg.Resolve("acme", "prod", "")
	if p := m.Env.Primary(); p == nil || p.Name != "web" {
		t.Fatalf("primary = %v, want web", p)
	}
}

// A machine hosts nothing, so it must never displace what serves traffic — but
// it must still beat a managed database, since `join` with no service names is
// asking for a shell and a database only opens a client.
func TestPrimaryRanksMachineBelowAppAboveDatabase(t *testing.T) {
	machine := &Service{Name: "vm", Role: RoleMachine, Connect: ConnectTailscaleSSH, Host: "p-dev-vm"}
	app := &Service{Name: "web", Role: RoleApp, Connect: ConnectTailscaleSSH, Host: "p-prod-web"}
	db := &Service{Name: "db", Role: RolePostgres, Connect: ConnectProviderAPI, Host: "p-prod-db"}

	// Machine listed first must still lose to the app.
	e := &Env{Project: "p", Env: "prod", Services: []*Service{machine, app}}
	if got := e.Primary(); got != app {
		t.Errorf("primary = %v, want the app", got.Name)
	}

	// With nothing serving, the machine wins over the database regardless of
	// declaration order — the old fallback took whichever came first.
	e = &Env{Project: "p", Env: "dev", Services: []*Service{db, machine}}
	if got := e.Primary(); got != machine {
		t.Errorf("primary = %v, want the machine", got.Name)
	}

	// A machine alone is still joinable.
	e = &Env{Project: "p", Env: "dev", Services: []*Service{machine}}
	if got := e.Primary(); got != machine {
		t.Errorf("primary = %v, want the machine", got)
	}
}

// The role has to survive a round trip through validation, or a manifest using
// it fails to load.
func TestMachineRoleValidates(t *testing.T) {
	e := &Env{Project: "p", Env: "dev", Services: []*Service{
		{Name: "vm", Role: RoleMachine, Connect: ConnectTailscaleSSH, Host: "p-dev-vm"},
	}}
	if err := e.Validate(); err != nil {
		t.Fatalf("machine role should validate: %v", err)
	}
}

func composeService(d *Deploy) *Env {
	d.Method, d.Path = "compose", "/srv/p"
	return &Env{Project: "p", Env: "prod", Services: []*Service{{
		Name: "web", Role: RoleApp, Connect: ConnectSSH, Host: "box", Deploy: d,
	}}}
}

func TestValidateDeployRegistry(t *testing.T) {
	ok := composeService(&Deploy{Registry: &RegistryLogin{Host: "ghcr.io", Username: "bot", Password: "env://GHCR"}})
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid registry login rejected: %v", err)
	}
	cases := map[string]struct {
		login RegistryLogin
		want  string
	}{
		"no host":        {RegistryLogin{Username: "bot", Password: "env://GHCR"}, "deploy.registry.host: required"},
		"no username":    {RegistryLogin{Host: "ghcr.io", Password: "env://GHCR"}, "deploy.registry.username: required"},
		"no password":    {RegistryLogin{Host: "ghcr.io", Username: "bot"}, "deploy.registry.password: required"},
		"raw password":   {RegistryLogin{Host: "ghcr.io", Username: "bot", Password: "ghp_rawtokenvalue"}, "not a resolvable secret pointer"},
		"unknown scheme": {RegistryLogin{Host: "ghcr.io", Username: "bot", Password: "nope://x"}, "not a resolvable secret pointer"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			l := c.login
			err := composeService(&Deploy{Registry: &l}).Validate()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if strings.Contains(err.Error(), "ghp_rawtokenvalue") {
				t.Errorf("error echoed the raw password: %v", err)
			}
		})
	}
}

func TestValidateDeployFiles(t *testing.T) {
	dir := t.TempDir()
	src := filepath.Join(dir, "override.yml")
	if err := os.WriteFile(src, []byte("services: {}\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	cases := map[string]struct {
		file DeployFile
		want string
	}{
		"ok":            {DeployFile{Src: src, Dest: "docker-compose.override.yml", Mode: "0640"}, ""},
		"ok subdir":     {DeployFile{Src: src, Dest: "tbot/config.yaml"}, ""},
		"no src":        {DeployFile{Dest: "x"}, ".src: required"},
		"missing src":   {DeployFile{Src: filepath.Join(dir, "nope"), Dest: "x"}, "no such file"},
		"dir src":       {DeployFile{Src: dir, Dest: "x"}, "not a regular file"},
		"no dest":       {DeployFile{Src: src}, ".dest: required"},
		"absolute dest": {DeployFile{Src: src, Dest: "/etc/passwd"}, "must be a path inside deploy.path"},
		"escaping dest": {DeployFile{Src: src, Dest: "../x"}, "must be a path inside deploy.path"},
		"inner dotdot":  {DeployFile{Src: src, Dest: "a/../../x"}, "must be a path inside deploy.path"},
		"dir dest":      {DeployFile{Src: src, Dest: "conf/"}, "must name a file"},
		"app.env":       {DeployFile{Src: src, Dest: "app.env"}, "written from the service's secrets"},
		"bad mode":      {DeployFile{Src: src, Dest: "x", Mode: "999"}, "must be octal"},
		"too wide mode": {DeployFile{Src: src, Dest: "x", Mode: "4755"}, "must be octal"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			err := composeService(&Deploy{Files: []DeployFile{c.file}}).Validate()
			if c.want == "" {
				if err != nil {
					t.Fatalf("rejected: %v", err)
				}
				return
			}
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
	dup := composeService(&Deploy{Files: []DeployFile{{Src: src, Dest: "x"}, {Src: src, Dest: "./x"}}})
	if err := dup.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate") {
		t.Errorf("err = %v, want duplicate dest", err)
	}
}

func TestDeployRegistryAndFilesAreComposeOnly(t *testing.T) {
	e := composeService(&Deploy{Registry: &RegistryLogin{Host: "ghcr.io", Username: "bot", Password: "env://GHCR"}})
	e.Services[0].Deploy.Method, e.Services[0].Deploy.Command = "script", "true"
	if err := e.Validate(); err == nil || !strings.Contains(err.Error(), "only to method compose") {
		t.Fatalf("err = %v", err)
	}
}

// A relative src is relative to the manifest, not to wherever houseparty runs,
// and an unquoted YAML mode keeps its octal spelling. The compose file it
// points at sits in the registry, so the loader must not report it as a broken
// manifest.
func TestLoadResolvesDeployFileSrcAgainstManifest(t *testing.T) {
	root := t.TempDir()
	writeManifest(t, root, "p/files/override.yml", "services: {}\n")
	writeManifest(t, root, "p/prod.yaml", `project: p
env: prod
services:
  - name: web
    role: app
    connect: ssh
    host: box
    deploy:
      method: compose
      path: /srv/p
      files: [{src: files/override.yml, dest: docker-compose.override.yml, mode: 0600}]
`)
	reg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	f := reg.Envs[0].Services[0].Deploy.Files[0]
	if want := filepath.Join(root, "p", "files", "override.yml"); f.Local() != want {
		t.Errorf("local = %s, want %s", f.Local(), want)
	}
	if m, err := f.FileMode(); err != nil || m != 0o600 {
		t.Errorf("mode = %o, %v; want 600", m, err)
	}
}

func TestLoadStillReportsUnreferencedBrokenYAML(t *testing.T) {
	root := t.TempDir()
	writeManifest(t, root, "p/prod.yaml", globexDev)
	writeManifest(t, root, "p/files/override.yml", "services: {}\n")
	if _, err := Load(root); err == nil || !strings.Contains(err.Error(), "override.yml") {
		t.Fatalf("err = %v, want the stray file reported", err)
	}
}

// ops/ at the root and any tests/ directory hold policy files and fixtures,
// not manifests, so their YAML is not reported; a broken manifest beside them
// still is.
func TestLoadSkipsOpsAndTestsYAML(t *testing.T) {
	root := t.TempDir()
	writeManifest(t, root, "p/prod.yaml", globexDev)
	writeManifest(t, root, "ops/review-policy.yaml", "rules: []\n")
	writeManifest(t, root, "p/metrics/tests/queue.test.yml", "rule_files: []\n")
	if _, err := Load(root); err != nil {
		t.Fatalf("err = %v, want ops/ and tests/ skipped", err)
	}
	writeManifest(t, root, "q/dev.yaml", "project: q\nenv: dev\nbogus: 1\n")
	_, err := Load(root)
	if err == nil || !strings.Contains(err.Error(), filepath.Join("q", "dev.yaml")) {
		t.Fatalf("err = %v, want q/dev.yaml reported", err)
	}
	if strings.Contains(err.Error(), "ops") || strings.Contains(err.Error(), "tests") {
		t.Errorf("err = %v, reports a skipped file", err)
	}
}

func filesEnv(d *Deploy) *Env {
	d.Method = "files"
	return &Env{Project: "p", Env: "prod", Services: []*Service{{
		Name: "scripts", Role: RoleCron, Connect: ConnectSSH, Host: "vm", SSHJump: "operator@jump.example.net", Deploy: d,
	}}}
}

func TestValidateFilesDeploy(t *testing.T) {
	ok := filesEnv(&Deploy{Checkout: "/src/scripts", Path: "/home/bot/scripts", RunAs: "bot", After: "true"})
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid files deploy rejected: %v", err)
	}
	cases := map[string]struct {
		deploy Deploy
		want   string
	}{
		"no checkout":   {Deploy{Path: "/x"}, "deploy.checkout: required"},
		"relative path": {Deploy{Checkout: "/src", Path: "x"}, "absolute path"},
		"prune escapes": {Deploy{Checkout: "/src", Path: "/x", Prune: []string{"../etc"}}, "deploy.prune[0]"},
		"prune dot":     {Deploy{Checkout: "/src", Path: "/x", Prune: []string{"src", "."}}, "deploy.prune[1]"},
		"prune abs":     {Deploy{Checkout: "/src", Path: "/x", Prune: []string{"/etc"}}, "deploy.prune[0]"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			d := c.deploy
			if err := filesEnv(&d).Validate(); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

func TestValidateRetire(t *testing.T) {
	ok := []string{"/etc/example/core.env", "/etc/systemd/system/example.service", "/opt/example", "/root/.vault-token"}
	if err := composeService(&Deploy{Retire: ok}).Validate(); err != nil {
		t.Fatalf("valid retire rejected on compose: %v", err)
	}
	if err := filesEnv(&Deploy{Checkout: "/src", Path: "/home/bot/scripts", Retire: ok}).Validate(); err != nil {
		t.Fatalf("valid retire rejected on files: %v", err)
	}
	cases := map[string]string{
		"relative":        "etc/example/core.env",
		"dot dot":         "/etc/example/../shadow",
		"trailing slash":  "/etc/example/",
		"root":            "/",
		"top level":       "/etc",
		"too broad":       "/etc/systemd",
		"a home":          "/home/bot",
		"under proc":      "/proc/1/mem",
		"glob":            "/etc/example/*.env",
		"ssh":             "/root/.ssh/authorized_keys",
		"the deploy path": "/srv/p",
		"above the path":  "/srv",
	}
	for name, p := range cases {
		t.Run(name, func(t *testing.T) {
			err := composeService(&Deploy{Retire: []string{"/opt/fine", p}}).Validate()
			if err == nil || !strings.Contains(err.Error(), "deploy.retire[1]") {
				t.Fatalf("%q: err = %v", p, err)
			}
		})
	}

	script := &Env{Project: "p", Env: "prod", Services: []*Service{{
		Name: "web", Role: RoleApp, Deploy: &Deploy{Method: "script", Command: "true", Retire: ok},
	}}}
	err := script.Validate()
	if err == nil || !strings.Contains(err.Error(), "only to methods compose and files") || !strings.Contains(err.Error(), "needs a host") {
		t.Fatalf("script deploy with retire: err = %v", err)
	}
}

func TestFilesFieldsAreFilesOnly(t *testing.T) {
	for _, d := range []Deploy{{RunAs: "bot"}, {Prune: []string{"src"}}} {
		e := composeService(&d)
		if err := e.Validate(); err == nil || !strings.Contains(err.Error(), "only to method files") {
			t.Fatalf("%+v: err = %v", d, err)
		}
	}
}

func TestSSHJumpIsSSHOnly(t *testing.T) {
	e := filesEnv(&Deploy{Checkout: "/src", Path: "/x"})
	e.Services[0].Connect = ConnectTailscaleSSH
	if err := e.Validate(); err == nil || !strings.Contains(err.Error(), "ssh_jump applies only") {
		t.Fatalf("err = %v", err)
	}
}

func TestValidateRollback(t *testing.T) {
	ok := filesEnv(&Deploy{Checkout: "/src", Path: "/x", Rollback: true})
	ok.Services[0].Health = &Health{Cmd: "true"}
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid rollback rejected: %v", err)
	}
	okCompose := composeService(&Deploy{Service: "app", Rollback: true})
	okCompose.Services[0].Health = &Health{HTTP: "http://box/healthz"}
	if err := okCompose.Validate(); err != nil {
		t.Fatalf("valid compose rollback rejected: %v", err)
	}

	noHealth := filesEnv(&Deploy{Checkout: "/src", Path: "/x", Rollback: true})
	if err := noHealth.Validate(); err == nil || !strings.Contains(err.Error(), "needs a health check") {
		t.Errorf("no health: err = %v", err)
	}
	wholeStack := composeService(&Deploy{Rollback: true})
	wholeStack.Services[0].Health = &Health{TCP: "box:80"}
	if err := wholeStack.Validate(); err != nil {
		t.Errorf("a whole-stack compose rollback is allowed: %v", err)
	}
	script := composeService(&Deploy{Rollback: true})
	script.Services[0].Deploy.Method, script.Services[0].Deploy.Command = "script", "true"
	script.Services[0].Health = &Health{TCP: "box:80"}
	if err := script.Validate(); err == nil || !strings.Contains(err.Error(), "only to methods compose and files") {
		t.Errorf("script: err = %v", err)
	}
}

func TestValidateEnvFiles(t *testing.T) {
	withEnvFiles := func(files map[string][]string) *Env {
		e := composeService(&Deploy{Service: "app", EnvFiles: files})
		e.Services[0].Secrets = map[string]string{"TOKEN": "env://T", "DB": "env://D"}
		return e
	}
	if err := withEnvFiles(map[string][]string{"mcp.env": {"TOKEN"}}).Validate(); err != nil {
		t.Fatalf("valid env_files rejected: %v", err)
	}
	cases := map[string]struct {
		files map[string][]string
		want  string
	}{
		"unknown key": {map[string][]string{"mcp.env": {"NOPE"}}, `key "NOPE" is not in`},
		"app.env":     {map[string][]string{"app.env": {"TOKEN"}}, "app.env is written from all"},
		"path":        {map[string][]string{"sub/mcp.env": {"TOKEN"}}, "plain file name"},
		"dotdot":      {map[string][]string{"..": {"TOKEN"}}, "plain file name"},
		"empty":       {map[string][]string{"mcp.env": {}}, "at least one key"},
		"twice":       {map[string][]string{"mcp.env": {"TOKEN", "TOKEN"}}, "listed twice"},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			if err := withEnvFiles(c.files).Validate(); err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
	files := filesEnv(&Deploy{Checkout: "/src", Path: "/x", EnvFiles: map[string][]string{"a.env": {"TOKEN"}}})
	if err := files.Validate(); err == nil || !strings.Contains(err.Error(), "only to method compose") {
		t.Errorf("files method: err = %v", err)
	}
}

func TestValidateServiceEnv(t *testing.T) {
	withEnv := func(env, secrets map[string]string) *Env {
		e := composeService(&Deploy{Service: "app"})
		e.Services[0].Env, e.Services[0].Secrets = env, secrets
		return e
	}
	ok := withEnv(
		map[string]string{"LISTEN": ":8080", "RECORDS_URL": "http://backend:8080", "FLAG": "", "MODEL": "gpt-4o@2026"},
		map[string]string{"DATABASE_URL": "vault://secret/p/prod#database_url"},
	)
	if err := ok.Validate(); err != nil {
		t.Fatalf("valid env rejected: %v", err)
	}
	cases := map[string]struct {
		env, secrets map[string]string
		want         string
	}{
		"overlap": {
			map[string]string{"TOKEN": "x"}, map[string]string{"TOKEN": "env://T"},
			`"TOKEN" is in both env and secrets`,
		},
		"pointer":      {map[string]string{"TOKEN": "vault://secret/p/prod#token"}, nil, `env "TOKEN" is a secret pointer`},
		"env pointer":  {map[string]string{"TOKEN": "env://T"}, nil, "literal config goes in env, credentials go in secrets as pointers"},
		"raw secret":   {map[string]string{"DB": "postgres://u:hunter2@db:5432/app"}, nil, `env "DB" looks like a raw secret`},
		"bad key":      {map[string]string{"records-url": "http://backend"}, nil, `env name "records-url" must be an environment variable name`},
		"empty key":    {map[string]string{"": "x"}, nil, `env name "" must be an environment variable name`},
		"newline":      {map[string]string{"MOTD": "a\nb"}, nil, `env "MOTD" must be a single line`},
		"carriage ret": {map[string]string{"MOTD": "a\rb"}, nil, `env "MOTD" must be a single line`},
	}
	for name, c := range cases {
		t.Run(name, func(t *testing.T) {
			err := withEnv(c.env, c.secrets).Validate()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
			if strings.Contains(err.Error(), "hunter2") {
				t.Fatalf("error carries the value: %v", err)
			}
		})
	}
}

func TestValidateEnvFilesTakeEnvKeys(t *testing.T) {
	e := composeService(&Deploy{Service: "app", EnvFiles: map[string][]string{"mcp.env": {"LISTEN", "TOKEN"}}})
	e.Services[0].Env = map[string]string{"LISTEN": ":8080"}
	e.Services[0].Secrets = map[string]string{"TOKEN": "env://T"}
	if err := e.Validate(); err != nil {
		t.Fatalf("env_files with keys from env and secrets rejected: %v", err)
	}
}

func TestValidateMigrate(t *testing.T) {
	if err := composeService(&Deploy{Service: "app", Migrate: "migrate"}).Validate(); err != nil {
		t.Fatalf("valid migrate rejected: %v", err)
	}
	for name, c := range map[string]struct {
		method, migrate, want string
	}{
		"not compose":        {"script", "migrate", "applies only to method compose"},
		"not a service name": {"compose", "migrate; id", "must be a compose service name"},
		"the app itself":     {"compose", "app", "not deploy.service"},
	} {
		t.Run(name, func(t *testing.T) {
			e := composeService(&Deploy{Service: "app", Command: "x", Migrate: c.migrate})
			e.Services[0].Deploy.Method = c.method
			err := e.Validate()
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want %q", err, c.want)
			}
		})
	}
}

func TestLoadReadsServiceEnv(t *testing.T) {
	root := t.TempDir()
	manifest := `project: p
env: prod
services:
  - name: api
    role: app
    connect: ssh
    host: box
    env:
      APP_LISTEN: ":8080"
      APP_BACKEND_URL: "http://backend:8080"
    secrets:
      APP_DATABASE_URL: vault://secret/acme/backend#database_url
`
	if err := os.WriteFile(filepath.Join(root, "p.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	reg, err := Load(root)
	if err != nil {
		t.Fatal(err)
	}
	got := reg.Envs[0].Services[0].Env
	if len(got) != 2 || got["APP_LISTEN"] != ":8080" || got["APP_BACKEND_URL"] != "http://backend:8080" {
		t.Errorf("Env = %v", got)
	}
}

func TestValidateSourcePaths(t *testing.T) {
	for _, c := range []struct {
		paths []string
		ok    bool
	}{
		{[]string{"runner", "mirror/compose.yml"}, true},
		{[]string{"../other"}, false},
		{[]string{"/abs"}, false},
		{[]string{"."}, false},
		{[]string{""}, false},
	} {
		e := &Env{Project: "p", Env: "e", Services: []*Service{{
			Name: "web", Role: RoleApp, Connect: ConnectTailscaleSSH, Host: "h",
			Source: &Source{Repo: "r", Paths: c.paths},
		}}}
		if err := e.Validate(); (err == nil) != c.ok {
			t.Errorf("paths %q: err = %v, want ok=%v", c.paths, err, c.ok)
		}
	}
}
