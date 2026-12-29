package deploy

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/registry"
)

func TestKamalIsGone(t *testing.T) {
	svc := &registry.Service{Name: "web", Deploy: &registry.Deploy{Method: "kamal", Path: "/srv/app"}}
	if _, err := Build(svc); err == nil {
		t.Fatal("kamal was removed; it should now be an unknown method")
	}
}

func TestComposePlanIsRemote(t *testing.T) {
	svc := &registry.Service{Name: "web", Host: "box", Connect: registry.ConnectTailscaleSSH, Deploy: &registry.Deploy{Method: "compose", Path: "/srv/app"}}
	p, err := Build(svc)
	if err != nil {
		t.Fatal(err)
	}
	if p.Remote == nil {
		t.Fatal("compose deploy should be marked remote (runs on the box)")
	}
	if !strings.Contains(strings.Join(p.Argv, " "), "docker compose") {
		t.Fatalf("argv = %v", p.Argv)
	}
	// No deploy.service means the whole compose file, not a named container.
	if strings.Contains(strings.Join(p.Argv, " "), "up -d ") {
		t.Fatalf("expected an untargeted up -d, got %v", p.Argv)
	}
}

func TestComposePlanTargetsNamedService(t *testing.T) {
	svc := &registry.Service{
		Name: "db", Host: "box", Connect: registry.ConnectTailscaleSSH,
		Deploy: &registry.Deploy{Method: "compose", Path: "/srv/app", Service: "db"},
	}
	p, err := Build(svc)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(p.Argv, " ")
	if !strings.Contains(got, "docker compose pull db") || !strings.Contains(got, "docker compose up -d db") {
		t.Fatalf("argv should target only the db compose service: %v", p.Argv)
	}
}

// runCompose runs a compose deploy's command against a fake docker that
// records each call and fails the ones that contain failOn.
func runCompose(t *testing.T, d registry.Deploy, failOn string) (calls []string, stderr string, err error) {
	t.Helper()
	dir := t.TempDir()
	log := filepath.Join(dir, "calls")
	fake := "#!/bin/sh\necho \"$*\" >>" + log + "\ncase \"$*\" in *\"" + failOn + "\"*) exit 1 ;; esac\n"
	if err := os.WriteFile(filepath.Join(dir, "docker"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	d.Method, d.Path = "compose", dir
	p, err := Build(&registry.Service{Name: "api", Host: "box", Connect: registry.ConnectSSH, Deploy: &d})
	if err != nil {
		t.Fatal(err)
	}
	cmd := exec.Command(p.Argv[0], p.Argv[1:]...)
	cmd.Env = append(os.Environ(), "PATH="+dir+":"+os.Getenv("PATH"))
	var errOut strings.Builder
	cmd.Stderr = &errOut
	err = cmd.Run()
	out, readErr := os.ReadFile(log)
	if readErr != nil {
		t.Fatal(readErr)
	}
	return strings.Split(strings.TrimSpace(string(out)), "\n"), errOut.String(), err
}

func TestComposeMigratesBeforeUp(t *testing.T) {
	for _, tc := range []struct {
		name   string
		deploy registry.Deploy
		want   []string
	}{
		{"one service", registry.Deploy{Service: "api", Migrate: "migrate"}, []string{
			"compose up --dry-run --no-recreate --no-deps -d api",
			"compose pull api",
			"compose pull migrate",
			"compose run --rm -T migrate",
			"compose up -d api",
		}},
		{"whole stack", registry.Deploy{Migrate: "migrate"}, []string{
			"compose config --quiet",
			"compose pull",
			"compose pull migrate",
			"compose run --rm -T migrate",
			"compose up -d",
		}},
		{"no migrate", registry.Deploy{Service: "api"}, []string{
			"compose up --dry-run --no-recreate --no-deps -d api",
			"compose pull api",
			"compose up -d api",
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls, stderr, err := runCompose(t, tc.deploy, "nothing")
			if err != nil {
				t.Fatalf("%v: %s", err, stderr)
			}
			if !slices.Equal(calls, tc.want) {
				t.Fatalf("docker calls = %q, want %q", calls, tc.want)
			}
		})
	}
}

func TestComposeFailedMigrationLeavesTheRunningVersion(t *testing.T) {
	calls, stderr, err := runCompose(t, registry.Deploy{Service: "api", Migrate: "migrate"}, "compose run")
	if err == nil {
		t.Fatal("a failed migration must fail the deploy")
	}
	if slices.Contains(calls, "compose up -d api") {
		t.Fatalf("up ran after a failed migration: %q", calls)
	}
	if !strings.Contains(stderr, "the running version was not changed") {
		t.Fatalf("stderr = %q", stderr)
	}
}

func TestRollbackNeverMigrates(t *testing.T) {
	image := "sha256:" + strings.Repeat("a", 64)
	for name, tc := range map[string]struct {
		deploy   registry.Deploy
		previous string
	}{
		"one service": {registry.Deploy{Method: "compose", Path: "/srv/api", Service: "api", Migrate: "migrate"}, image},
		"whole stack": {registry.Deploy{Method: "compose", Path: "/srv/api", Migrate: "migrate"}, "api=" + image},
	} {
		t.Run(name, func(t *testing.T) {
			p, err := BuildRollback(&registry.Service{Name: "api", Host: "box", Deploy: &tc.deploy}, tc.previous)
			if err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(p.Argv, " "); strings.Contains(got, "migrate") {
				t.Fatalf("rollback runs the migration: %s", got)
			}
		})
	}
}

func TestRenderPlan(t *testing.T) {
	svc := &registry.Service{Name: "web", Deploy: &registry.Deploy{Method: "render", Service: "srv-x"}}
	p, err := Build(svc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(p.Argv, " "), "srv-x") {
		t.Fatalf("argv = %v", p.Argv)
	}
}

func TestScriptRequiresCommand(t *testing.T) {
	svc := &registry.Service{Name: "web", Deploy: &registry.Deploy{Method: "script"}}
	if _, err := Build(svc); err == nil {
		t.Fatal("expected error for script method without command")
	}
}

func TestNoDeployConfig(t *testing.T) {
	if _, err := Build(&registry.Service{Name: "web"}); err == nil {
		t.Fatal("expected error when no deploy config")
	}
}

func TestUnknownMethod(t *testing.T) {
	svc := &registry.Service{Name: "web", Deploy: &registry.Deploy{Method: "magic"}}
	if _, err := Build(svc); err == nil {
		t.Fatal("expected error for unknown method")
	}
}

// A compose deploy must validate before it pulls. `up -d app` on a project whose
// image variable is unset fails with "invalid service", naming neither the
// variable nor the file it comes from — which is the state every freshly
// provisioned standard-web box is in.
func TestComposeDeployValidatesBeforePulling(t *testing.T) {
	p, err := Build(&registry.Service{
		Name: "web", Host: "box", Connect: registry.ConnectSSH,
		Deploy: &registry.Deploy{Method: "compose", Path: "/srv/proj", Service: "app"},
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	cmd := strings.Join(p.Argv, " ")

	if !strings.Contains(cmd, "up --dry-run --no-recreate --no-deps -d app") {
		t.Errorf("deploy must pre-flight with `up --dry-run`, got: %s", cmd)
	}
	// `config --quiet` is not a substitute: a profiled service stays out of the
	// model `config` validates even when named, so it exits 0 on a project
	// `up -d <svc>` refuses.
	if strings.Contains(cmd, "config --quiet") {
		t.Errorf("config --quiet does not catch an empty image; got: %s", cmd)
	}
	if !strings.Contains(cmd, "/srv/proj/.env") {
		t.Errorf("the hint must name the env file to edit, got: %s", cmd)
	}
	if strings.Count(cmd, "--no-deps") != 1 {
		t.Errorf("only the pre-flight skips depends_on; the real up must wait for it, got: %s", cmd)
	}
	if i, j := strings.Index(cmd, "--dry-run"), strings.Index(cmd, "compose pull"); i < 0 || j < 0 || i > j {
		t.Errorf("the check must come before the pull, got: %s", cmd)
	}
}

func TestComposeDeployWholeStackStillValidates(t *testing.T) {
	p, err := Build(&registry.Service{
		Name: "web", Host: "box", Connect: registry.ConnectSSH,
		Deploy: &registry.Deploy{Method: "compose", Path: "/srv/proj"},
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	cmd := strings.Join(p.Argv, " ")
	if !strings.Contains(cmd, "docker compose config --quiet ||") {
		t.Errorf("whole-stack deploy must pre-flight with config --quiet, got: %s", cmd)
	}
	if strings.Contains(cmd, "--dry-run") {
		t.Errorf("a whole-stack dry run waits on completion one-shots forever, got: %s", cmd)
	}
	if !strings.Contains(cmd, "this stack") {
		t.Errorf("message should say 'this stack' when no service is named, got: %s", cmd)
	}
}

func composeWithSecrets() *registry.Service {
	return &registry.Service{
		Name: "web", Host: "box", Connect: registry.ConnectSSH,
		Deploy: &registry.Deploy{Method: "compose", Path: "/srv/proj", Service: "app"},
		Secrets: map[string]string{
			"STRIPE_KEY":   "vault://secret/proj/prod#stripe",
			"DATABASE_URL": "env://PROJ_DB_URL",
		},
	}
}

// The file has to be in place before the pre-flight, which is the first thing
// that reads it.
func TestComposeDeployWritesAppEnvFirst(t *testing.T) {
	p, err := Build(composeWithSecrets())
	if err != nil {
		t.Fatal(err)
	}
	cmd := p.Argv[len(p.Argv)-1]
	if i, j := strings.Index(cmd, `mv -f "$tmp" 'app.env'`), strings.Index(cmd, "--dry-run"); i < 0 || j < 0 || i > j {
		t.Fatalf("app.env must be written before the pre-flight, got: %s", cmd)
	}
	if got := strings.Join(p.AppEnvKeys(), ","); got != "DATABASE_URL,STRIPE_KEY" {
		t.Errorf("keys = %s", got)
	}
	if got := p.AppEnvPath(); got != "/srv/proj/app.env" {
		t.Errorf("path = %s", got)
	}
}

func TestComposeDeployWithoutSecretsLeavesAppEnvAlone(t *testing.T) {
	p, err := Build(&registry.Service{Name: "web", Host: "box", Connect: registry.ConnectSSH, Deploy: &registry.Deploy{Method: "compose", Path: "/srv/proj"}})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(p.Argv[len(p.Argv)-1], AppEnvFile) || p.AppEnv != nil {
		t.Fatalf("a service with no secrets must not touch app.env: %v", p.Argv)
	}
}

// The write step runs for real in a temp dir: it must replace the file whole,
// leave it 0600 and leave no temp file behind.
func TestWriteAppEnvCommandReplacesAtomically(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, AppEnvFile), []byte("OLD=1\nSTALE=2\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("sh", "-c", writeAppEnvCommand(dir)+"true")
	c.Dir = dir
	c.Stdin = bytes.NewReader(frame([]byte("NEW=\"x\"\n")))
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("%v: %s", err, out)
	}
	got, err := os.ReadFile(filepath.Join(dir, AppEnvFile))
	if err != nil {
		t.Fatal(err)
	}
	if string(got) != "NEW=\"x\"\n" {
		t.Errorf("app.env = %q, want only the new content", got)
	}
	fi, _ := os.Stat(filepath.Join(dir, AppEnvFile))
	if mode := fi.Mode().Perm(); mode != 0o600 {
		t.Errorf("mode = %o, want 600", mode)
	}
	entries, _ := os.ReadDir(dir)
	if len(entries) != 1 {
		t.Errorf("temp file left behind: %v", entries)
	}
}

// The deploy path is operator input; shell syntax in it must reach the error
// message as text and never run.
func TestWriteAppEnvCommandQuotesPath(t *testing.T) {
	dir := t.TempDir()
	marker := filepath.Join(dir, "ran")
	odd := `/srv/a"b $(touch ` + marker + `) ` + "`touch " + marker + "`"
	c := exec.Command("sh", "-c", writeAppEnvCommand(odd)+"true")
	c.Dir = dir
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	defer os.Chmod(dir, 0o700)
	out, err := c.CombinedOutput()
	if err == nil {
		t.Fatalf("write into a read-only dir must fail, got: %s", out)
	}
	if want := "deploy aborted: could not write " + odd + "/app.env"; !strings.Contains(string(out), want) {
		t.Errorf("stderr = %q, want it to contain %q", out, want)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Error("shell syntax in the deploy path was executed")
	}
}

type fakeResolver map[string]string

func (f fakeResolver) CanResolve(string) bool { return true }
func (f fakeResolver) Resolve(p string) (string, error) {
	if v, ok := f[p]; ok {
		return v, nil
	}
	return "", fmt.Errorf("vault: no secret at %s", p)
}

func TestRenderAppEnv(t *testing.T) {
	p, _ := Build(composeWithSecrets())
	got, err := p.RenderAppEnv(fakeResolver{
		"vault://secret/proj/prod#stripe": `sk_"live"$1`,
		"env://PROJ_DB_URL":               "postgres://u:p@db/app",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := appEnvHeader +
		"DATABASE_URL=\"postgres://u:p@db/app\"\n" +
		"STRIPE_KEY=\"sk_\\\"live\\\"\\$1\"\n"
	if string(got) != want {
		t.Errorf("app.env =\n%s\nwant\n%s", got, want)
	}
}

// One unresolvable pointer fails the whole render, and the error names the key
// and scheme without carrying any value that did resolve.
func TestRenderAppEnvFailureNamesKeyNotValue(t *testing.T) {
	p, _ := Build(composeWithSecrets())
	_, err := p.RenderAppEnv(fakeResolver{"env://PROJ_DB_URL": "canary-db-password"})
	if err == nil {
		t.Fatal("expected an error when a pointer does not resolve")
	}
	if !strings.Contains(err.Error(), "STRIPE_KEY") || !strings.Contains(err.Error(), "vault://") {
		t.Errorf("error should name the key and scheme: %v", err)
	}
	if strings.Contains(err.Error(), "canary") {
		t.Errorf("error leaked a value: %v", err)
	}
}

func TestEncodeEnvValueRejectsNUL(t *testing.T) {
	if _, err := encodeEnvValue("a\x00b"); err == nil {
		t.Fatal("a NUL byte cannot be delivered as an env var")
	}
}

// The encoding is only right if compose reads back exactly what was written,
// so this checks it against the real env_file parser when docker is present.
func TestEncodeEnvValueRoundTripsThroughCompose(t *testing.T) {
	if testing.Short() {
		t.Skip("runs docker compose")
	}
	if err := exec.Command("docker", "compose", "version").Run(); err != nil {
		t.Skip("docker compose not available")
	}
	values := map[string]string{
		"BACKSLASH":  `a\b\`,
		"QUOTES":     `q"u'o"te`,
		"DOLLAR":     `$HOME ${HOME} $$ $`,
		"NEWLINES":   "l1\nl2\r\nl3",
		"HASH":       "x #not a comment",
		"SPACES":     "  lead and trail  ",
		"ESCAPELIKE": `\n\t\\n`,
		"UNICODE":    "pässwörd✓",
		"EMPTY":      "",
	}
	dir := t.TempDir()
	var env strings.Builder
	for k, v := range values {
		enc, err := encodeEnvValue(v)
		if err != nil {
			t.Fatal(err)
		}
		fmt.Fprintf(&env, "%s=%s\n", k, enc)
	}
	compose := "services:\n  app:\n    image: alpine\n    env_file: [{path: app.env, required: false}]\n"
	for name, body := range map[string]string{"compose.yaml": compose, AppEnvFile: env.String()} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	c := exec.Command("docker", "compose", "config", "--format", "json")
	c.Dir = dir
	out, err := c.Output()
	if err != nil {
		t.Fatalf("docker compose config: %v", err)
	}
	var cfg struct {
		Services map[string]struct {
			Environment map[string]string `json:"environment"`
		} `json:"services"`
	}
	if err := json.Unmarshal(out, &cfg); err != nil {
		t.Fatal(err)
	}
	got := cfg.Services["app"].Environment
	for k, want := range values {
		// config re-escapes a literal $ as $$ in its own output.
		if g := strings.ReplaceAll(got[k], "$$", "$"); g != want {
			t.Errorf("%s: compose read %q, wrote %q", k, g, want)
		}
	}
}

func composeWithFilesAndLogin() *registry.Service {
	svc := composeWithSecrets()
	svc.Deploy.Registry = &registry.RegistryLogin{Host: "ghcr.io", Username: "bot", Password: "env://GHCR"}
	svc.Deploy.Files = []registry.DeployFile{
		{Src: "/local/override.yml", Dest: "docker-compose.override.yml"},
		{Src: "/local/tbot.yaml", Dest: "tbot/config.yaml", Mode: "0600"},
	}
	return svc
}

// The script reads frames in the order RenderStdin writes them, and everything
// has to be on the box — and the login done — before the pre-flight, which
// already resolves the private image.
func TestComposeDeployStepOrder(t *testing.T) {
	p, err := Build(composeWithFilesAndLogin())
	if err != nil {
		t.Fatal(err)
	}
	cmd := p.Argv[len(p.Argv)-1]
	steps := []string{
		`mv -f "$tmp" 'app.env'`,
		`mv -f "$tmp" 'docker-compose.override.yml'`,
		`mkdir -p 'tbot'`,
		`chmod 0600 "$tmp" && mv -f "$tmp" 'tbot/config.yaml'`,
		`docker login 'ghcr.io' -u 'bot' --password-stdin`,
		"up --dry-run",
		"compose pull",
	}
	last := -1
	for _, s := range steps {
		i := strings.Index(cmd, s)
		if i < 0 || i < last {
			t.Fatalf("%q missing or out of order in: %s", s, cmd)
		}
		last = i
	}
	if got := p.DestPath(p.Files[1]); got != "/srv/proj/tbot/config.yaml" {
		t.Errorf("dest path = %s", got)
	}
	if p.Files[0].Mode != 0o644 {
		t.Errorf("default mode = %o, want 644", p.Files[0].Mode)
	}
}

func TestComposeDeployRejectsBadFileMode(t *testing.T) {
	svc := composeWithFilesAndLogin()
	svc.Deploy.Files[0].Mode = "rw-r--r--"
	if _, err := Build(svc); err == nil {
		t.Fatal("expected a non-octal mode to fail")
	}
}

func TestPlanWithNothingToSendReadsNoStdin(t *testing.T) {
	p, _ := Build(&registry.Service{Name: "web", Host: "box", Connect: registry.ConnectSSH, Deploy: &registry.Deploy{Method: "compose", Path: "/srv/proj"}})
	if p.HasStdin() || strings.Contains(p.Argv[len(p.Argv)-1], "read -r") {
		t.Fatalf("a plan with nothing to deliver must not read stdin: %v", p.Argv)
	}
}

func readFiles(m map[string]string) func(string) ([]byte, error) {
	return func(p string) ([]byte, error) {
		if v, ok := m[p]; ok {
			return []byte(v), nil
		}
		return nil, os.ErrNotExist
	}
}

func TestRenderStdinFramesInOrder(t *testing.T) {
	p, _ := Build(composeWithFilesAndLogin())
	got, err := p.RenderStdin(fakeResolver{
		"vault://secret/proj/prod#stripe": "s", "env://PROJ_DB_URL": "d", "env://GHCR": "tok",
	}, readFiles(map[string]string{"/local/override.yml": "ov", "/local/tbot.yaml": "tb\n"}))
	if err != nil {
		t.Fatal(err)
	}
	env := appEnvHeader + "DATABASE_URL=\"d\"\nSTRIPE_KEY=\"s\"\n"
	want := fmt.Sprintf("%d\n%s2\nov3\ntb\n3\ntok", len(env), env)
	if string(got) != want {
		t.Errorf("stdin =\n%q\nwant\n%q", got, want)
	}
}

func TestRenderStdinFailures(t *testing.T) {
	secretsOK := fakeResolver{"vault://secret/proj/prod#stripe": "canary-s", "env://PROJ_DB_URL": "canary-d", "env://GHCR": "canary-tok"}
	filesOK := readFiles(map[string]string{"/local/override.yml": "ov", "/local/tbot.yaml": "tb"})
	cases := []struct {
		name  string
		res   fakeResolver
		files func(string) ([]byte, error)
		want  string
	}{
		{"missing file", secretsOK, readFiles(map[string]string{"/local/override.yml": "ov"}), "deploy file tbot/config.yaml"},
		{"password unresolved", fakeResolver{"vault://secret/proj/prod#stripe": "canary-s", "env://PROJ_DB_URL": "canary-d"}, filesOK, "registry password for ghcr.io (env://)"},
		{"password empty", fakeResolver{"vault://secret/proj/prod#stripe": "canary-s", "env://PROJ_DB_URL": "canary-d", "env://GHCR": "\n"}, filesOK, "resolved to an empty value"},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, _ := Build(composeWithFilesAndLogin())
			_, err := p.RenderStdin(c.res, c.files)
			if err == nil || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want it to contain %q", err, c.want)
			}
			if strings.Contains(err.Error(), "canary") {
				t.Errorf("error leaked a value: %v", err)
			}
		})
	}
}

// A truncated stream must fail the write and leave the old file in place.
func TestWriteFileCommandRejectsAShortFrame(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "f"), []byte("old"), 0o644); err != nil {
		t.Fatal(err)
	}
	c := exec.Command("sh", "-c", writeFileCommand("f", 0o644, "f")+"true")
	c.Dir = dir
	c.Stdin = strings.NewReader("10\nshort")
	if out, err := c.CombinedOutput(); err == nil {
		t.Fatalf("a short frame must fail: %s", out)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "f")); string(got) != "old" {
		t.Errorf("file = %q, want the old content kept", got)
	}
	if entries, _ := os.ReadDir(dir); len(entries) != 1 {
		t.Errorf("temp file left behind: %v", entries)
	}
}

func TestRenderAppEnvSortsEnvAndSecretsTogether(t *testing.T) {
	svc := composeWithSecrets()
	svc.Env = map[string]string{"LISTEN": ":8080", "ZONE": "", "APP_URL": "http://app:8080"}
	p, err := Build(svc)
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(p.AppEnvKeys(), ","); got != "APP_URL,DATABASE_URL,LISTEN,STRIPE_KEY,ZONE" {
		t.Errorf("keys = %s", got)
	}
	got, err := p.RenderAppEnv(fakeResolver{
		"vault://secret/proj/prod#stripe": "sk",
		"env://PROJ_DB_URL":               "db",
	})
	if err != nil {
		t.Fatal(err)
	}
	want := appEnvHeader +
		"APP_URL=\"http://app:8080\"\n" +
		"DATABASE_URL=\"db\"\n" +
		"LISTEN=\":8080\"\n" +
		"STRIPE_KEY=\"sk\"\n" +
		"ZONE=\"\"\n"
	if string(got) != want {
		t.Errorf("app.env =\n%s\nwant\n%s", got, want)
	}
}

func TestRenderAppEnvSameBytesWhenKeyMovesToEnv(t *testing.T) {
	values := map[string]string{
		"plain":   "http://backend:8080",
		"special": `a "b" $c \d #e `,
		"empty":   "",
	}
	for name, v := range values {
		t.Run(name, func(t *testing.T) {
			res := fakeResolver{"vault://secret/proj/prod#stripe": "sk", "env://PROJ_DB_URL": "db", "vault://secret/proj/prod#moved": v}
			before := composeWithSecrets()
			before.Secrets["MOVED"] = "vault://secret/proj/prod#moved"
			after := composeWithSecrets()
			after.Env = map[string]string{"MOVED": v}

			var out [2][]byte
			for i, svc := range []*registry.Service{before, after} {
				svc.Deploy.EnvFiles = map[string][]string{"moved.env": {"MOVED", "STRIPE_KEY"}}
				p, err := Build(svc)
				if err != nil {
					t.Fatal(err)
				}
				if out[i], err = p.RenderStdin(res, os.ReadFile); err != nil {
					t.Fatal(err)
				}
			}
			if !bytes.Equal(out[0], out[1]) {
				t.Errorf("stdin differs:\nsecrets:\n%s\nenv:\n%s", out[0], out[1])
			}
		})
	}
}

func TestEnvOnlyServiceGetsAppEnv(t *testing.T) {
	compose := composeWithSecrets()
	compose.Secrets, compose.Env = nil, map[string]string{"LISTEN": ":8080"}
	files := filesService("/home/bot/scripts", "bot", "true")
	files.Env = map[string]string{"LISTEN": ":8080"}
	for name, svc := range map[string]*registry.Service{"compose": compose, "files": files} {
		t.Run(name, func(t *testing.T) {
			p, err := Build(svc)
			if err != nil {
				t.Fatal(err)
			}
			if !p.HasAppEnv() || !p.HasStdin() || !strings.Contains(p.Argv[len(p.Argv)-1], AppEnvFile) {
				t.Fatalf("an env-only service must write app.env: %v", p.Argv)
			}
			got, err := p.RenderAppEnv(fakeResolver{})
			if err != nil {
				t.Fatal(err)
			}
			if want := appEnvHeader + "LISTEN=\":8080\"\n"; string(got) != want {
				t.Errorf("app.env = %q, want %q", got, want)
			}
		})
	}
}
