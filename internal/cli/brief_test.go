package cli

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/notify"
)

func briefServer(t *testing.T, sent *map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/messages" {
			t.Errorf("%s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer mbx_example" {
			t.Errorf("Authorization = %q", got)
		}
		if err := json.NewDecoder(r.Body).Decode(sent); err != nil {
			t.Error(err)
		}
		w.Write([]byte(`{"message_id":"00000000-0000-4000-8000-000000000011"}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

func runBriefWith(t *testing.T, args ...string) (map[string]any, string) {
	t.Helper()
	isolatedHome(t)
	t.Setenv("PATH", t.TempDir())
	var sent map[string]any
	t.Setenv("MAILBOX_URL", briefServer(t, &sent).URL)
	t.Setenv("MAILBOX_TOKEN", "mbx_example")
	var out bytes.Buffer
	ctx := &Context{Cfg: &config.Config{RegistryPath: t.TempDir()}, Out: &out, Err: &out}
	if err := runBrief(ctx, args); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	return sent, out.String()
}

func TestBriefSendsDigestByTypeRoute(t *testing.T) {
	sent, out := runBriefWith(t)
	if sent["type"] != "DIGEST" {
		t.Errorf("type = %v", sent["type"])
	}
	if _, ok := sent["to"]; ok {
		t.Errorf("to = %v, want none so the DIGEST route picks recipients", sent["to"])
	}
	body, _ := sent["body"].(map[string]any)
	if s, _ := body["subject"].(string); s == "" {
		t.Errorf("body = %v, want a subject", sent["body"])
	}
	if !strings.Contains(out, "by type route") {
		t.Errorf("out = %q", out)
	}
}

func TestBriefToOverridesTheRoute(t *testing.T) {
	sent, _ := runBriefWith(t, "--to", "human:operator")
	to, _ := sent["to"].([]any)
	if len(to) != 1 || to[0] != "human:operator" {
		t.Errorf("to = %v, want [human:operator]", sent["to"])
	}
}

func TestBriefNeedsAToken(t *testing.T) {
	isolatedHome(t)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("MAILBOX_TOKEN", "")
	var out bytes.Buffer
	ctx := &Context{Cfg: &config.Config{RegistryPath: t.TempDir()}, Out: &out, Err: &out}
	err := runBrief(ctx, nil)
	if err == nil || !strings.Contains(err.Error(), "MAILBOX_TOKEN") {
		t.Errorf("err = %v, want one naming MAILBOX_TOKEN", err)
	}
}

func TestBriefPostsToTheConfiguredWebhook(t *testing.T) {
	isolatedHome(t)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("MAILBOX_TOKEN", "")
	var sent map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		json.NewDecoder(r.Body).Decode(&sent)
	}))
	defer srv.Close()
	var out bytes.Buffer
	cfg := &config.Config{RegistryPath: t.TempDir(), Notifier: notify.Config{Backend: notify.Webhook, WebhookURL: srv.URL}}
	if err := runBrief(&Context{Cfg: cfg, Out: &out, Err: &out}, nil); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if sent["type"] != "DIGEST" {
		t.Errorf("sent = %v", sent)
	}
}

func TestBriefWithNoNotifierSendsNothing(t *testing.T) {
	isolatedHome(t)
	t.Setenv("PATH", t.TempDir())
	t.Setenv("MAILBOX_TOKEN", "")
	var out bytes.Buffer
	cfg := &config.Config{RegistryPath: t.TempDir(), Notifier: notify.Config{Backend: notify.None}}
	if err := runBrief(&Context{Cfg: cfg, Out: &out, Err: &out}, nil); err != nil {
		t.Fatalf("%v\n%s", err, out.String())
	}
	if !strings.Contains(out.String(), "not sent") {
		t.Errorf("out = %q", out.String())
	}
}
