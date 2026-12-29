package cli

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/secrets"
)

const secretsManifest = `project: proj
env: prod
services:
  - name: web
    role: app
    connect: ssh
    host: box
    deploy:
      method: compose
      path: /srv/proj
      service: app
    secrets:
      STRIPE_KEY: env://HP_TEST_STRIPE
      DATABASE_URL: env://HP_TEST_DB
`

// fakeSSH puts an ssh on PATH that records its argv and stdin instead of
// connecting, and returns the directory it records into.
func fakeSSH(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' \"$@\" >\"" + dir + "/argv\"\ncat >\"" + dir + "/stdin\"\n"
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	return dir
}

func deployCtx(t *testing.T, res secrets.Resolver) (*Context, *bytes.Buffer) {
	t.Helper()
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "prod.yaml"), []byte(secretsManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	return &Context{Cfg: &config.Config{RegistryPath: root}, Out: &out, Err: &out, Resolver: res}, &out
}

type refusingResolver struct{ t *testing.T }

func (refusingResolver) CanResolve(string) bool { return true }
func (r refusingResolver) Resolve(p string) (string, error) {
	r.t.Errorf("dry-run resolved %s", p)
	return "", errors.New("unreachable")
}

func TestDeployDryRunNamesKeysWithoutResolving(t *testing.T) {
	ctx, out := deployCtx(t, refusingResolver{t})
	ctx.DryRun = true
	if err := runDeploy(ctx, []string{"proj", "prod", "web"}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	if !strings.Contains(got, "/srv/proj/app.env") || !strings.Contains(got, "DATABASE_URL, STRIPE_KEY") {
		t.Errorf("dry-run should name the file and keys: %s", got)
	}
	if !strings.Contains(got, "values redacted") {
		t.Errorf("dry-run should say the values are redacted: %s", got)
	}
}

func TestScriptDeployExit75KeepsItsOwnFailure(t *testing.T) {
	isolatedHome(t)
	root := t.TempDir()
	manifest := `project: proj
env: prod
services:
  - name: job
    role: cron
    connect: ssh
    host: box
    deploy:
      method: script
      command: exit 75
`
	if err := os.WriteFile(filepath.Join(root, "prod.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	ctx := &Context{Cfg: &config.Config{RegistryPath: root}, Out: &out, Err: &out}
	err := runDeploy(ctx, []string{"proj", "prod", "job"})
	if err == nil || !strings.Contains(err.Error(), "exit status 75") || strings.Contains(err.Error(), "deploy lock") {
		t.Fatalf("script deploy = %v\n%s", err, &out)
	}
}

func TestDeploySendsSecretsOnStdinOnly(t *testing.T) {
	rec := fakeSSH(t)
	t.Setenv("HP_TEST_STRIPE", "canary-stripe")
	t.Setenv("HP_TEST_DB", "canary-db")
	ctx, out := deployCtx(t, secrets.Default())
	if err := runDeploy(ctx, []string{"proj", "prod", "web"}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	argv, _ := os.ReadFile(filepath.Join(rec, "argv"))
	stdin, _ := os.ReadFile(filepath.Join(rec, "stdin"))
	if strings.Contains(string(argv), "canary") || strings.Contains(out.String(), "canary") {
		t.Errorf("a secret value reached argv or output:\nargv: %s\nout: %s", argv, out)
	}
	for _, want := range []string{`DATABASE_URL="canary-db"`, `STRIPE_KEY="canary-stripe"`} {
		if !strings.Contains(string(stdin), want) {
			t.Errorf("stdin is missing %s:\n%s", want, stdin)
		}
	}
}

func TestDeployAbortsBeforeSSHWhenASecretDoesNotResolve(t *testing.T) {
	rec := fakeSSH(t)
	t.Setenv("HP_TEST_DB", "canary-db")
	t.Setenv("HP_TEST_STRIPE", "")
	os.Unsetenv("HP_TEST_STRIPE")
	ctx, _ := deployCtx(t, secrets.Default())
	err := runDeploy(ctx, []string{"proj", "prod", "web"})
	if err == nil {
		t.Fatal("expected the deploy to fail")
	}
	if !strings.Contains(err.Error(), "STRIPE_KEY") || !strings.Contains(err.Error(), "env://") {
		t.Errorf("error should name the key and scheme: %v", err)
	}
	if strings.Contains(err.Error(), "canary") {
		t.Errorf("error leaked a value: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(rec, "argv")); statErr == nil {
		t.Error("ssh ran even though a secret did not resolve")
	}
}

// prodBoxManifest writes a manifest whose deploy.path is a local directory, so
// the remote script the deploy sends can be run here for real.
func prodBoxManifest(t *testing.T, res secrets.Resolver) (ctx *Context, out *bytes.Buffer, box string) {
	t.Helper()
	root, box := t.TempDir(), t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, "proj", "files"), 0o755); err != nil {
		t.Fatal(err)
	}
	override := "services:\n  tbot:\n    image: ghcr.io/acme/tbot\n"
	if err := os.WriteFile(filepath.Join(root, "proj", "files", "override.yml"), []byte(override), 0o600); err != nil {
		t.Fatal(err)
	}
	manifest := `project: proj
env: prod
services:
  - name: web
    role: app
    connect: ssh
    host: box
    deploy:
      method: compose
      path: ` + box + `
      service: app
      registry: {host: ghcr.io, username: acme-bot, password: env://HP_TEST_GHCR}
      files:
        - {src: files/override.yml, dest: docker-compose.override.yml}
        - {src: files/override.yml, dest: tbot/config.yaml, mode: 0600}
    secrets:
      STRIPE_KEY: env://HP_TEST_STRIPE
`
	if err := os.WriteFile(filepath.Join(root, "proj", "prod.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	out = &bytes.Buffer{}
	return &Context{Cfg: &config.Config{RegistryPath: root}, Out: out, Err: out, Resolver: res}, out, box
}

func TestDeployDryRunListsFilesAndLoginWithoutResolving(t *testing.T) {
	ctx, out, box := prodBoxManifest(t, refusingResolver{t})
	ctx.DryRun = true
	if err := runDeploy(ctx, []string{"proj", "prod", "web"}); err != nil {
		t.Fatal(err)
	}
	got := out.String()
	for _, want := range []string{
		box + "/docker-compose.override.yml (0644, 47 bytes)",
		box + "/tbot/config.yaml (0600, 47 bytes)",
		"docker login ghcr.io -u acme-bot, password via stdin (redacted)",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("dry-run should contain %q:\n%s", want, got)
		}
	}
}

// The whole round trip: the deploy's ssh argv and stdin are recorded, then the
// script the box would run is run here against a fake docker. Everything has
// to land where it should, and the password only on docker login's stdin.
func TestDeployDeliversFilesAndLoginOverOneSession(t *testing.T) {
	rec := fakeSSH(t)
	t.Setenv("HP_TEST_STRIPE", "canary-stripe")
	t.Setenv("HP_TEST_GHCR", "canary-ghcr-token")
	ctx, out, box := prodBoxManifest(t, secrets.Default())
	if err := runDeploy(ctx, []string{"proj", "prod", "web"}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	argv, _ := os.ReadFile(filepath.Join(rec, "argv"))
	stdin, _ := os.ReadFile(filepath.Join(rec, "stdin"))
	if strings.Contains(string(argv), "canary") || strings.Contains(out.String(), "canary") {
		t.Fatalf("a secret reached argv or output:\nargv: %s\nout: %s", argv, out)
	}

	bin := t.TempDir()
	fakeDocker := "#!/bin/sh\nif [ \"$1\" = login ]; then printf '%s\\n' \"$@\" >\"" + bin + "/login-argv\"; cat >\"" + bin + "/login-stdin\"; fi\n"
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(fakeDocker), 0o755); err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(string(argv)), "\n")
	box1 := asShellSees(t, []string{lines[len(lines)-1]})
	c := exec.Command(box1[0], box1[1:]...)
	// The box script takes its deploy lock under $HOME; keep it off this machine's home.
	c.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"), "HOME="+t.TempDir())
	c.Stdin = bytes.NewReader(stdin)
	if o, err := c.CombinedOutput(); err != nil {
		t.Fatalf("remote script: %v\n%s", err, o)
	}

	check := func(name, want string, mode os.FileMode) {
		t.Helper()
		got, err := os.ReadFile(filepath.Join(box, name))
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(string(got), want) {
			t.Errorf("%s = %q, want it to contain %q", name, got, want)
		}
		if fi, _ := os.Stat(filepath.Join(box, name)); fi.Mode().Perm() != mode {
			t.Errorf("%s mode = %o, want %o", name, fi.Mode().Perm(), mode)
		}
	}
	check("app.env", `STRIPE_KEY="canary-stripe"`, 0o600)
	check("docker-compose.override.yml", "ghcr.io/acme/tbot", 0o644)
	check("tbot/config.yaml", "ghcr.io/acme/tbot", 0o600)

	loginArgv, _ := os.ReadFile(filepath.Join(bin, "login-argv"))
	loginStdin, _ := os.ReadFile(filepath.Join(bin, "login-stdin"))
	if got := string(loginArgv); got != "login\nghcr.io\n-u\nacme-bot\n--password-stdin\n" {
		t.Errorf("docker login argv = %q", got)
	}
	if string(loginStdin) != "canary-ghcr-token" {
		t.Errorf("docker login stdin = %q, want exactly the password", loginStdin)
	}
}

func TestDeployAbortsBeforeSSHWhenTheRegistryPasswordDoesNotResolve(t *testing.T) {
	rec := fakeSSH(t)
	t.Setenv("HP_TEST_STRIPE", "canary-stripe")
	os.Unsetenv("HP_TEST_GHCR")
	ctx, _, _ := prodBoxManifest(t, secrets.Default())
	err := runDeploy(ctx, []string{"proj", "prod", "web"})
	if err == nil || !strings.Contains(err.Error(), "registry password for ghcr.io (env://)") {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "canary") {
		t.Errorf("error leaked a value: %v", err)
	}
	if _, statErr := os.Stat(filepath.Join(rec, "argv")); statErr == nil {
		t.Error("ssh ran even though the password did not resolve")
	}
}

func TestDeployRequiresExactScope(t *testing.T) {
	ctx, out := deployCtx(t, refusingResolver{t})
	ctx.DryRun = true
	for _, tc := range []struct {
		name string
		args []string
		want string
	}{
		{"omitted", []string{"proj", "prod"}, "usage"},
		{"empty", []string{"proj", "prod", ""}, "nonempty"},
		{"extra", []string{"proj", "prod", "web", "worker"}, "usage"},
		{"unknown option", []string{"proj", "prod", "web", "--wacth"}, "unknown deploy option"},
		{"fuzzy project", []string{"prj", "prod", "web"}, "no exact match"},
		{"fuzzy env", []string{"proj", "pd", "web"}, "no exact match"},
		{"fuzzy service", []string{"proj", "prod", "wb"}, "no exact match"},
		{"mixed targets", []string{"proj", "prod", "web", "--all"}, "usage"},
		{"empty with all", []string{"proj", "prod", "", "--all"}, "nonempty"},
		{"leftover flag", []string{"proj", "prod", "web", "--", "--watch"}, "unknown deploy option"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			out.Reset()
			err := runDeploy(ctx, tc.args)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("deploy %v returned %v, want %q", tc.args, err, tc.want)
			}
			if out.Len() != 0 {
				t.Fatalf("invalid target produced output %q", out)
			}
		})
	}
	for _, args := range [][]string{{"proj", "prod", "web"}, {"proj", "prod", "--all"}} {
		out.Reset()
		if err := runDeploy(ctx, args); err != nil {
			t.Fatal(err)
		}
		if !strings.HasPrefix(out.String(), "# Deploy targets (1)\n# proj/prod/web (compose)\n") {
			t.Fatalf("deploy %v omitted resolved scope from its preview: %s", args, out)
		}
	}
}

func TestActionsRefuseIncompleteRegistryAfterDiscovery(t *testing.T) {
	for _, tc := range []struct {
		name     string
		manifest string
		issue    string
	}{
		{"duplicate", secretsManifest, "duplicate env"},
		{"malformed", "project: broken\nunknown_field: true\n", "unknown_field"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx, out := deployCtx(t, refusingResolver{t})
			ctx.DryRun = true
			if err := os.WriteFile(filepath.Join(ctx.Cfg.RegistryPath, "second.yaml"), []byte(tc.manifest), 0o600); err != nil {
				t.Fatal(err)
			}
			if err := runFind(ctx, []string{"proj", "prod", "web"}); err != nil {
				t.Fatalf("find could not browse the partial registry: %v", err)
			}
			if !strings.Contains(out.String(), "incomplete registry") {
				t.Fatalf("discovery omitted the warning: %s", out)
			}
			out.Reset()
			for _, err := range []error{
				runJoin(ctx, []string{"proj", "prod", "web"}),
				runRun(ctx, []string{"proj", "prod", "web", "--", "true"}),
				runDeploy(ctx, []string{"proj", "prod", "web"}),
			} {
				if err == nil || !strings.Contains(err.Error(), tc.issue) {
					t.Errorf("action returned %v, want %q", err, tc.issue)
				}
			}
			if out.Len() != 0 {
				t.Errorf("invalid registry produced an action plan: %s", out)
			}
		})
	}
}

func TestActionsRejectInactiveServices(t *testing.T) {
	for _, status := range []string{"suspended", "retired"} {
		t.Run(status, func(t *testing.T) {
			ctx, out := deployCtx(t, refusingResolver{t})
			ctx.DryRun = true
			manifest := strings.Replace(secretsManifest, "    role: app\n", "    role: app\n    status: "+status+"\n    status_reason: maintenance\n", 1)
			if err := os.WriteFile(filepath.Join(ctx.Cfg.RegistryPath, "prod.yaml"), []byte(manifest), 0o600); err != nil {
				t.Fatal(err)
			}
			for _, err := range []error{
				runJoin(ctx, []string{"proj", "prod"}),
				runJoin(ctx, []string{"proj", "prod", "web"}),
				runRun(ctx, []string{"proj", "prod", "web", "--", "true"}),
				runDeploy(ctx, []string{"proj", "prod", "web"}),
				runDeploy(ctx, []string{"proj", "prod", "--all"}),
			} {
				want := "proj/prod/web is " + status
				if err == nil || !strings.Contains(err.Error(), want) {
					t.Errorf("action returned %v, want %q", err, want)
				}
			}
			if out.Len() != 0 {
				t.Errorf("inactive service produced an action plan: %s", out)
			}
		})
	}
}

func TestBulkDeployValidatesEveryPlanBeforeResolvingInputs(t *testing.T) {
	ctx, out := deployCtx(t, refusingResolver{t})
	manifest := secretsManifest + `  - name: db
    role: postgres
    connect: provider-api
    host: db.local
    deploy: {method: compose, path: /srv/db}
`
	if err := os.WriteFile(filepath.Join(ctx.Cfg.RegistryPath, "prod.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	err := runDeploy(ctx, []string{"proj", "prod", "--all"})
	if err == nil || !strings.Contains(err.Error(), "needs an SSH connection") {
		t.Fatalf("bulk deploy returned %v, want invalid compose connection", err)
	}
	if out.Len() != 0 {
		t.Errorf("invalid plan produced a partial deploy preview: %s", out)
	}
}
