package notify

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

type request struct {
	path, auth, contentType string
	body                    map[string]any
}

func recorder(t *testing.T, status int, reply string) (*httptest.Server, *request) {
	t.Helper()
	var got request
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost {
			t.Errorf("method = %s", r.Method)
		}
		got.path, got.auth, got.contentType = r.URL.Path, r.Header.Get("Authorization"), r.Header.Get("Content-Type")
		if err := json.NewDecoder(r.Body).Decode(&got.body); err != nil {
			t.Error(err)
		}
		w.WriteHeader(status)
		w.Write([]byte(reply))
	}))
	t.Cleanup(srv.Close)
	return srv, &got
}

func noLookup() (string, error) { return "", errors.New("no lookup in this test") }

func TestOpenPicksTheBackend(t *testing.T) {
	t.Setenv(URLEnv, "https://mailbox.example.net")
	t.Setenv(TokenEnv, "mbx_example")
	for _, tc := range []struct {
		cfg  Config
		want string
	}{
		{Config{}, "*notify.MailboxNotifier"},
		{Config{Backend: Mailbox}, "*notify.MailboxNotifier"},
		{Config{Backend: Webhook, WebhookURL: "http://example.invalid"}, "*notify.WebhookNotifier"},
		{Config{Backend: None}, "notify.Discard"},
	} {
		n, err := Open(tc.cfg, noLookup)
		if err != nil {
			t.Fatalf("%+v: %v", tc.cfg, err)
		}
		if got := fmt.Sprintf("%T", n); got != tc.want {
			t.Errorf("%+v: got %s, want %s", tc.cfg, got, tc.want)
		}
	}
	if _, err := Open(Config{Backend: "pigeon"}, noLookup); err == nil {
		t.Error("unknown backend opened")
	}
	if _, err := Open(Config{Backend: Webhook}, noLookup); err == nil {
		t.Error("webhook without a URL opened")
	}
}

func TestMailboxNeedsAToken(t *testing.T) {
	t.Setenv(TokenEnv, "")
	if _, err := Open(Config{}, noLookup); !errors.Is(err, ErrNoToken) {
		t.Fatalf("err = %v, want ErrNoToken", err)
	}
}

func TestMailboxLooksUpTheURLWhenUnset(t *testing.T) {
	t.Setenv(URLEnv, "")
	t.Setenv(TokenEnv, "mbx_example")
	if _, err := MailboxFromEnv(noLookup); err == nil || !strings.Contains(err.Error(), URLEnv+" is unset") {
		t.Errorf("failed lookup: err = %v", err)
	}
	n, err := MailboxFromEnv(func() (string, error) { return "https://mailbox.example.net", nil })
	if err != nil || n.URL != "https://mailbox.example.net" {
		t.Errorf("notifier = %+v, err = %v", n, err)
	}
}

func TestMailboxPostsTheMessage(t *testing.T) {
	srv, got := recorder(t, http.StatusOK, `{"message_id":"00000000-0000-4000-8000-000000000011"}`)
	t.Setenv(URLEnv, srv.URL+"/")
	t.Setenv(TokenEnv, "mbx_example")
	n, err := Open(Config{}, noLookup)
	if err != nil {
		t.Fatal(err)
	}

	id, err := n.Send(context.Background(), Message{Type: "DEPLOY_RESULT", To: []string{"agent:rex"}, Body: map[string]string{"result": "ok"}})
	if err != nil {
		t.Fatal(err)
	}
	if id != "00000000-0000-4000-8000-000000000011" {
		t.Errorf("id = %q", id)
	}
	if got.path != "/v1/messages" || got.auth != "Bearer mbx_example" || got.contentType != "application/json" {
		t.Errorf("request = %+v", got)
	}
	if got.body["type"] != "DEPLOY_RESULT" {
		t.Errorf("type = %v", got.body["type"])
	}
	if to, _ := got.body["to"].([]any); len(to) != 1 || to[0] != "agent:rex" {
		t.Errorf("to = %v", got.body["to"])
	}
	if body, _ := got.body["body"].(map[string]any); body["result"] != "ok" {
		t.Errorf("body = %v", got.body["body"])
	}
}

func TestMailboxLeavesOutToForTheTypeRoute(t *testing.T) {
	srv, got := recorder(t, http.StatusOK, `{"message_id":"x"}`)
	n := &MailboxNotifier{URL: srv.URL, Token: "mbx_example"}
	if _, err := n.Send(context.Background(), Message{Type: "SHIPPED", Body: map[string]string{}}); err != nil {
		t.Fatal(err)
	}
	if _, ok := got.body["to"]; ok {
		t.Errorf("to = %v, want none", got.body["to"])
	}
}

func TestMailboxReportsTheServersError(t *testing.T) {
	srv, _ := recorder(t, http.StatusBadRequest, `{"error":"SHIPPED has no routes"}`)
	n := &MailboxNotifier{URL: srv.URL, Token: "mbx_example"}
	_, err := n.Send(context.Background(), Message{Type: "SHIPPED", Body: map[string]string{}})
	if err == nil || err.Error() != "mailbox: 400 Bad Request: SHIPPED has no routes" {
		t.Errorf("err = %v", err)
	}
}

func TestWebhookPostsJSON(t *testing.T) {
	srv, got := recorder(t, http.StatusNoContent, "")
	n, err := Open(Config{Backend: Webhook, WebhookURL: srv.URL + "/hook"}, noLookup)
	if err != nil {
		t.Fatal(err)
	}
	id, err := n.Send(context.Background(), Message{Type: "SHIPPED", Body: map[string]string{"service": "proj/prod/web"}})
	if err != nil {
		t.Fatal(err)
	}
	if id != "" {
		t.Errorf("id = %q, want none", id)
	}
	if got.path != "/hook" || got.auth != "" || got.contentType != "application/json" {
		t.Errorf("request = %+v", got)
	}
	if body, _ := got.body["body"].(map[string]any); got.body["type"] != "SHIPPED" || body["service"] != "proj/prod/web" {
		t.Errorf("payload = %v", got.body)
	}
}

func TestWebhookFailsOnANon2xx(t *testing.T) {
	srv, _ := recorder(t, http.StatusInternalServerError, "boom")
	n := &WebhookNotifier{URL: srv.URL}
	_, err := n.Send(context.Background(), Message{Type: "SHIPPED"})
	if err == nil || !strings.Contains(err.Error(), "500") || !strings.Contains(err.Error(), "boom") {
		t.Errorf("err = %v", err)
	}
}

func TestNoneSendsNothing(t *testing.T) {
	n, err := Open(Config{Backend: None}, noLookup)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := n.Send(context.Background(), Message{Type: "SHIPPED"}); err != nil {
		t.Fatal(err)
	}
}

func TestMailboxFindWorkReadsOneReference(t *testing.T) {
	var method, query, auth string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		method, query, auth = r.Method, r.URL.Path+"?"+r.URL.RawQuery, r.Header.Get("Authorization")
		fmt.Fprint(w, `{"work":[{"correlationid":"work:1","links":[{"kind":"work_ref","ref":"https://github.com/a/b/issues/1"}]}]}`)
	}))
	defer srv.Close()
	n := &MailboxNotifier{URL: srv.URL, Token: "k"}
	var out struct {
		Work []struct {
			CorrelationID string `json:"correlationid"`
		} `json:"work"`
	}
	if err := n.FindWork(context.Background(), "work_ref", "https://github.com/a/b/issues/1", &out); err != nil {
		t.Fatal(err)
	}
	if method != http.MethodGet || auth != "Bearer k" ||
		query != "/v1/work?kind=work_ref&limit=100&ref=https%3A%2F%2Fgithub.com%2Fa%2Fb%2Fissues%2F1" {
		t.Errorf("request = %s %s %s", method, query, auth)
	}
	if len(out.Work) != 1 || out.Work[0].CorrelationID != "work:1" {
		t.Errorf("work = %+v", out)
	}
}
