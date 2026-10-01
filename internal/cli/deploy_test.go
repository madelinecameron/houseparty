package cli

import (
	"bytes"
	"errors"
	"os"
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
