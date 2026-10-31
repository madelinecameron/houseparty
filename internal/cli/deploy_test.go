package cli

import (
	"bytes"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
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
	if runtime.GOOS == "darwin" {
		t.Skip("the remote script reads frames with head -c, which on macOS consumes the whole pipe; deploy boxes run GNU head")
	}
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
	c.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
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
