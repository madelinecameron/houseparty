package deploy

import (
	"bytes"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

func composeWithEnvFiles(dir string) *Plan {
	svc := composeWithSecrets()
	svc.Deploy.Path = dir
	svc.Deploy.EnvFiles = map[string][]string{
		"stripe.env": {"STRIPE_KEY"},
		"both.env":   {"STRIPE_KEY", "DATABASE_URL"},
	}
	p, err := Build(svc)
	if err != nil {
		panic(err)
	}
	return p
}

func TestEnvFilesPlan(t *testing.T) {
	p := composeWithEnvFiles("/srv/proj")
	if got := p.EnvFileNames(); strings.Join(got, ",") != "both.env,stripe.env" {
		t.Errorf("EnvFileNames = %v", got)
	}
	if got := p.EnvFilePath("stripe.env"); got != "/srv/proj/stripe.env" {
		t.Errorf("EnvFilePath = %q", got)
	}
	cmd := p.Argv[2]
	app, both, stripe, preflight := strings.Index(cmd, "'app.env.XXXXXX'"), strings.Index(cmd, "'both.env.XXXXXX'"),
		strings.Index(cmd, "'stripe.env.XXXXXX'"), strings.Index(cmd, "--dry-run")
	if app < 0 || both < app || stripe < both || preflight < stripe {
		t.Errorf("want app.env, both.env, stripe.env, then the pre-flight:\n%s", cmd)
	}
	if strings.Contains(cmd, "vault://") || strings.Contains(cmd, "env://") {
		t.Error("the command must not carry pointers")
	}
}

func TestEnvFileHoldsOnlyItsKeys(t *testing.T) {
	p := composeWithEnvFiles("/srv/proj")
	res := fakeResolver{"vault://secret/proj/prod#stripe": "s", "env://PROJ_DB_URL": "d"}
	got, err := p.RenderEnvFile(res, "stripe.env")
	if err != nil {
		t.Fatal(err)
	}
	if want := appEnvHeader + "STRIPE_KEY=\"s\"\n"; string(got) != want {
		t.Errorf("stripe.env = %q, want %q", got, want)
	}
}

// countingResolver counts lookups, to show each pointer resolves once.
type countingResolver struct {
	fakeResolver
	n map[string]int
}

func (c countingResolver) Resolve(p string) (string, error) {
	c.n[p]++
	return c.fakeResolver.Resolve(p)
}

// The whole remote command runs here with a docker that does nothing, so the
// files are really written from the frames, in the order RenderStdin sends
// them.
func TestEnvFilesWrittenEndToEnd(t *testing.T) {
	dir := t.TempDir()
	bin := t.TempDir()
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte("#!/bin/sh\nexit 0\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	p := composeWithEnvFiles(dir)
	res := countingResolver{fakeResolver{"vault://secret/proj/prod#stripe": "s", "env://PROJ_DB_URL": "d"}, map[string]int{}}
	stdin, err := p.RenderStdin(res, os.ReadFile)
	if err != nil {
		t.Fatal(err)
	}
	for ptr, n := range res.n {
		if n != 1 {
			t.Errorf("%s resolved %d times, want once", ptr, n)
		}
	}
	c := exec.Command(p.Argv[0], p.Argv[1:]...)
	c.Dir = dir
	c.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	c.Stdin = bytes.NewReader(stdin)
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("remote script: %v\n%s", err, out)
	}
	for name, want := range map[string]string{
		"app.env":    "DATABASE_URL=\"d\"\nSTRIPE_KEY=\"s\"\n",
		"both.env":   "DATABASE_URL=\"d\"\nSTRIPE_KEY=\"s\"\n",
		"stripe.env": "STRIPE_KEY=\"s\"\n",
	} {
		path := filepath.Join(dir, name)
		b, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		if string(b) != appEnvHeader+want {
			t.Errorf("%s = %q", name, b)
		}
		if fi, _ := os.Stat(path); fi.Mode().Perm() != 0o600 {
			t.Errorf("%s mode = %o, want 0600", name, fi.Mode().Perm())
		}
	}
}
