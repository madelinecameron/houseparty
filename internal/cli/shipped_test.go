package cli

import (
	"bytes"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/secrets"
	"github.com/madelinecameron/workplace-protocols/repoid"
)

func sourcedDeployCtx(t *testing.T, ssh string) (*Context, *bytes.Buffer, *[]Shipped) {
	t.Helper()
	isolatedHome(t)
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "ssh"), []byte(ssh), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, "prod.yaml"), []byte(sourcedManifest), 0o600); err != nil {
		t.Fatal(err)
	}
	var out bytes.Buffer
	var shipped []Shipped
	ctx := &Context{Cfg: &config.Config{RegistryPath: root}, Out: &out, Err: &out, Resolver: secrets.Default(),
		SendShipped: func(m Shipped) error { shipped = append(shipped, m); return nil }}
	return ctx, &out, &shipped
}

const revisionSSH = "#!/bin/sh\ncase \"$*\" in *REVISION*) echo 0123456789abcdef0123456789abcdef01234567;; *) cat >/dev/null;; esac\n"

func TestProdDeploySendsShipped(t *testing.T) {
	ctx, out, shipped := sourcedDeployCtx(t, revisionSSH)
	if err := runDeploy(ctx, []string{"proj", "prod", "web"}); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	want := Shipped{
		RepoID:      repoid.RepoID("https://github.com/example/proj", ""),
		Environment: "prod",
		Service:     "proj/prod/web",
		HeadSHA:     "0123456789abcdef0123456789abcdef01234567",
	}
	if len(*shipped) != 1 || (*shipped)[0] != want {
		t.Errorf("shipped = %+v, want [%+v]", *shipped, want)
	}
}

func TestFailedDeploySendsNoShipped(t *testing.T) {
	ctx, _, shipped := sourcedDeployCtx(t, "#!/bin/sh\ncat >/dev/null\nexit 3\n")
	if err := runDeploy(ctx, []string{"proj", "prod", "web"}); err == nil {
		t.Fatal("expected the deploy to fail")
	}
	if len(*shipped) != 0 {
		t.Errorf("shipped = %+v, want none", *shipped)
	}
}

func shippedLines(t *testing.T, send func(Shipped) error) []string {
	t.Helper()
	ctx, out, _ := sourcedDeployCtx(t, revisionSSH)
	ctx.SendShipped = send
	if err := runDeploy(ctx, []string{"proj", "prod", "web"}); err != nil {
		t.Fatalf("a mail failure failed the deploy: %v", err)
	}
	var lines []string
	for _, line := range strings.Split(out.String(), "\n") {
		if strings.Contains(line, "SHIPPED") || strings.Contains(line, "CONTEXT") {
			lines = append(lines, line)
		}
	}
	return lines
}

func TestShippedFailureOnlyWarns(t *testing.T) {
	warning := shippedLines(t, func(Shipped) error {
		return errors.New("mailbox: 502 Bad Gateway\nupstream down")
	})
	if len(warning) != 1 || !strings.Contains(warning[0], "could not send SHIPPED: mailbox: 502 Bad Gateway") {
		t.Errorf("want one warning line, got %q", warning)
	}
}

func TestShippedWithNoRoutesIsQuiet(t *testing.T) {
	lines := shippedLines(t, func(Shipped) error {
		return errors.New("mailbox: 400 Bad Request: mail: SHIPPED has no routes\nCONTEXT: PL/pgSQL function mail.send")
	})
	if len(lines) != 0 {
		t.Errorf("want no SHIPPED output, got %q", lines)
	}
}

func TestShippedOnlyForProd(t *testing.T) {
	var out bytes.Buffer
	sent := 0
	ctx := &Context{Out: &out, Err: &out, SendShipped: func(Shipped) error { sent++; return nil }}
	svc := &registry.Service{Name: "web"}
	for _, r := range []history.Record{
		{Project: "proj", Env: "staging", Service: "web", OK: true, Repo: "https://github.com/example/proj"},
		{Project: "proj", Env: "prod", Service: "web", OK: false, Repo: "https://github.com/example/proj"},
	} {
		announceShipped(ctx, svc, r)
	}
	if sent != 0 {
		t.Errorf("sent %d SHIPPED, want 0", sent)
	}
	announceShipped(ctx, svc, history.Record{Project: "proj", Env: "prod", Service: "web", OK: true})
	if sent != 0 || !strings.Contains(out.String(), "declares no source repo") {
		t.Errorf("sent = %d, out = %q", sent, out.String())
	}
}

func TestSendShippedUsesTheTypeRoute(t *testing.T) {
	var got map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/messages" || r.Header.Get("Authorization") != "Bearer mbx_example" {
			t.Errorf("%s %s auth=%q", r.Method, r.URL.Path, r.Header.Get("Authorization"))
		}
		json.NewDecoder(r.Body).Decode(&got)
		w.Write([]byte(`{"message_id":"00000000-0000-4000-8000-000000000011"}`))
	}))
	defer srv.Close()
	t.Setenv("MAILBOX_URL", srv.URL)
	t.Setenv("MAILBOX_TOKEN", "mbx_example")

	if err := (&Context{Cfg: &config.Config{}}).sendShipped(Shipped{RepoID: "abc", Environment: "prod"}); err != nil {
		t.Fatal(err)
	}
	if got["type"] != "SHIPPED" {
		t.Errorf("type = %v", got["type"])
	}
	if _, ok := got["to"]; ok {
		t.Errorf("to = %v, want none", got["to"])
	}
}
