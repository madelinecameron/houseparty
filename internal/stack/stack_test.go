package stack

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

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

// devbox is the compose-less case: a box that hosts nothing still has to render
// a bootstrap and a manifest, and callers key on an empty Compose to decide
// whether to write a compose artifact at all.
func TestDevboxRendersWithoutCompose(t *testing.T) {
	st, err := Load("devbox", "")
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	r, err := st.Render(Vars{
		Project: "acme", Env: "dev", Hostname: "acme-dev-machine",
		TSAuthKey: "tskey-abc", TSTags: "tag:dev-vm",
	})
	if err != nil {
		t.Fatal(err)
	}
	if r.Compose != "" {
		t.Fatalf("devbox should declare no compose file, got:\n%s", r.Compose)
	}
	if strings.Contains(r.Bootstrap, "${compose}") {
		t.Fatal("bootstrap references ${compose} but the stack declares none")
	}
	for _, marker := range []string{"${project}", "${env}", "${hostname}", "${tsauthkey}", "${tstags}"} {
		if strings.Contains(r.Bootstrap, marker) {
			t.Fatalf("bootstrap still contains %s", marker)
		}
	}
	if err := r.Env.Validate(); err != nil {
		t.Fatalf("scaffolded devbox manifest is invalid: %v", err)
	}

	box := r.Env.Find("box")
	if box == nil {
		t.Fatalf("no box service in %+v", r.Env.Services)
	}
	if box.Role != registry.RoleMachine {
		t.Fatalf("box role = %q, want machine", box.Role)
	}
	// A stack pinned to one hypervisor keeps that fact through rendering, so a
	// manifest scaffolded without --provision still says where the box lives.
	if box.Provider != "proxmox" {
		t.Fatalf("box provider = %q, want proxmox", box.Provider)
	}
	if primary := r.Env.Primary(); primary == nil || primary.Name != "box" {
		t.Fatalf("primary = %+v, want the box", primary)
	}
	// tag:dev-vm is the only tag a dev box's join key may carry; any other tag
	// makes the join fail.
	if len(box.Tags) != 1 || box.Tags[0] != "tag:dev-vm" {
		t.Fatalf("tags = %v, want only tag:dev-vm", box.Tags)
	}
}

func TestDevboxBootstrapGuardsTheKnownFailures(t *testing.T) {
	st, _ := Load("devbox", "")
	r, err := st.Render(Vars{Project: "acme", Env: "dev", Hostname: "acme-dev-machine"})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"--accept-routes=false",
		"--advertise-tags=",
		"--ssh",
		"enable-linger",
		"-p Linger --value",
	} {
		if !strings.Contains(r.Bootstrap, want) {
			t.Fatalf("bootstrap is missing %q", want)
		}
	}
}

func TestDevboxBootstrapCanRunAgain(t *testing.T) {
	st, _ := Load("devbox", "")
	r, err := st.Render(Vars{Project: "acme", Env: "dev", Hostname: "acme-dev-machine", TSAuthKey: "${TS_AUTHKEY:-}"})
	if err != nil {
		t.Fatal(err)
	}
	b := r.Bootstrap
	joined := strings.Index(b, `.BackendState == "Running"`)
	noKey := strings.Index(b, "Set TS_AUTHKEY")
	up := strings.Index(b, "tailscale up")
	if joined < 0 || noKey < joined || up < joined {
		t.Fatal("the already-joined check must come before the key check and tailscale up")
	}
	if !strings.Contains(b[joined:], "\n  fi\n") {
		t.Fatal("the key check and tailscale up must sit inside the already-joined branch")
	}

	cmd := exec.Command("bash", "-n")
	cmd.Stdin = strings.NewReader(b)
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	for _, bad := range []string{"BEGIN CERTIFICATE", "update-ca-certificates", "git clone", "auth/approle", "vault-token"} {
		if strings.Contains(b, bad) {
			t.Errorf("unexpected bootstrap operation %q", bad)
		}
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

func renderStandardWeb(t *testing.T) *Rendered {
	t.Helper()
	st, err := Load("standard-web", "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := st.Render(Vars{Project: "p", Env: "prod", Hostname: "p-prod-web"})
	if err != nil {
		t.Fatal(err)
	}
	return r
}

// The backup installer is its own artifact (so an existing box can run it) and
// part of the bootstrap (so a new box gets it), and both must be valid bash.
func TestStandardWebInstallsBackups(t *testing.T) {
	r := renderStandardWeb(t)
	if r.Backup == "" {
		t.Fatal("standard-web should render a backup installer")
	}
	if strings.Contains(r.Backup, "${project}") || strings.Contains(r.Backup, "${env}") {
		t.Fatalf("backup installer still has stack placeholders:\n%s", r.Backup)
	}
	if strings.Contains(r.Bootstrap, "${backup}") || !strings.Contains(r.Bootstrap, "systemctl enable --now p-pg-backup.timer") {
		t.Fatalf("backup installer not spliced into the bootstrap:\n%s", r.Bootstrap)
	}
	for _, want := range []string{
		"install -d -m 0700 /srv/p/backups",
		"docker compose exec -T db pg_dump -U p -Fc p_prod",
		"OnCalendar=*-*-* 03:15:00 UTC",
		"Persistent=true",
	} {
		if !strings.Contains(r.Backup, want) {
			t.Errorf("backup installer is missing %q", want)
		}
	}
	for name, script := range map[string]string{"backup": r.Backup, "bootstrap": r.Bootstrap} {
		c := exec.Command("bash", "-n")
		c.Stdin = strings.NewReader(script)
		if out, err := c.CombinedOutput(); err != nil {
			t.Errorf("%s is not valid bash: %v\n%s", name, err, out)
		}
	}
}

// The manifest documents the retention; the script enforces it. They are two
// spellings of one number and must not drift.
func TestStandardWebBackupRetentionMatchesManifest(t *testing.T) {
	r := renderStandardWeb(t)
	db := r.Env.Find("db")
	if db == nil || db.Backups == nil {
		t.Fatal("db should declare a backup policy")
	}
	days := strings.TrimSuffix(db.Backups.Retention, "d")
	if !strings.Contains(r.Backup, "retention_days="+days+"\n") {
		t.Errorf("backup script retention does not match backups.retention %q", db.Backups.Retention)
	}
}

// Runs the rendered backup script against a fake docker in a temp dir: the
// dump lands 0600 in a 0700 dir, and only dumps past the retention are pruned.
func TestStandardWebBackupScriptRuns(t *testing.T) {
	r := renderStandardWeb(t)
	_, rest, ok := strings.Cut(r.Backup, "<<'BACKUP'\n")
	script, _, ok2 := strings.Cut(rest, "\nBACKUP\n")
	if !ok || !ok2 {
		t.Fatal("could not find the backup script in the installer")
	}
	srv := t.TempDir()
	backups := filepath.Join(srv, "backups")
	if err := os.Mkdir(backups, 0o700); err != nil {
		t.Fatal(err)
	}
	script = strings.ReplaceAll(script, "/srv/p", srv)

	bin := t.TempDir()
	docker := "#!/bin/sh\necho \"$@\" >\"" + bin + "/argv\"\nprintf PGDMP\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(docker), 0o755); err != nil {
		t.Fatal(err)
	}
	old := filepath.Join(backups, "p_prod-2020-01-01T000000Z.dump")
	recent := filepath.Join(backups, "p_prod-recent.dump")
	other := filepath.Join(backups, "unrelated.dump")
	for _, f := range []string{old, recent, other} {
		if err := os.WriteFile(f, nil, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	past := time.Now().Add(-15 * 24 * time.Hour)
	for _, f := range []string{old, other} {
		if err := os.Chtimes(f, past, past); err != nil {
			t.Fatal(err)
		}
	}
	thirteenDays := time.Now().Add(-13 * 24 * time.Hour)
	if err := os.Chtimes(recent, thirteenDays, thirteenDays); err != nil {
		t.Fatal(err)
	}

	c := exec.Command("bash", "-c", script)
	c.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("backup script: %v\n%s", err, out)
	}
	if argv, _ := os.ReadFile(filepath.Join(bin, "argv")); string(argv) != "compose exec -T db pg_dump -U p -Fc p_prod\n" {
		t.Errorf("docker argv = %q", argv)
	}
	dumps, _ := filepath.Glob(filepath.Join(backups, "p_prod-20*.dump"))
	var fresh string
	for _, d := range dumps {
		if d != old {
			fresh = d
		}
	}
	if fresh == "" {
		t.Fatalf("no new dump written; output:\n%s", out)
	}
	if b, _ := os.ReadFile(fresh); string(b) != "PGDMP" {
		t.Errorf("dump = %q", b)
	}
	if fi, _ := os.Stat(fresh); fi.Mode().Perm() != 0o600 {
		t.Errorf("dump mode = %o, want 600", fi.Mode().Perm())
	}
	if _, err := os.Stat(old); err == nil {
		t.Error("a dump past the retention was not deleted")
	}
	for _, keep := range []string{recent, other} {
		if _, err := os.Stat(keep); err != nil {
			t.Errorf("%s should have been kept: %v", filepath.Base(keep), err)
		}
	}
	if leftovers, _ := filepath.Glob(filepath.Join(backups, "*.partial")); len(leftovers) > 0 {
		t.Errorf("partial dump left behind: %v", leftovers)
	}
}

// A failed pg_dump must not leave a dump-shaped file that looks like a backup.
func TestStandardWebBackupScriptFailsCleanly(t *testing.T) {
	r := renderStandardWeb(t)
	_, rest, _ := strings.Cut(r.Backup, "<<'BACKUP'\n")
	script, _, _ := strings.Cut(rest, "\nBACKUP\n")
	srv := t.TempDir()
	if err := os.Mkdir(filepath.Join(srv, "backups"), 0o700); err != nil {
		t.Fatal(err)
	}
	script = strings.ReplaceAll(script, "/srv/p", srv)
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nprintf partial\nexit 1\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("bash", "-c", script)
	c.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := c.CombinedOutput(); err == nil {
		t.Fatalf("a failed pg_dump must fail the run:\n%s", out)
	}
	if entries, _ := os.ReadDir(filepath.Join(srv, "backups")); len(entries) != 0 {
		t.Errorf("failed run left files: %v", entries)
	}
}

func TestDevboxHasNoBackup(t *testing.T) {
	st, _ := Load("devbox", "")
	r, err := st.Render(Vars{Project: "c", Env: "dev", Hostname: "c-dev-machine"})
	if err != nil {
		t.Fatal(err)
	}
	if r.Backup != "" || strings.Contains(r.Bootstrap, "${backup}") {
		t.Fatalf("devbox should have no backup installer")
	}
}
