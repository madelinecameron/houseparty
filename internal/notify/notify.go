// Package notify sends houseparty's messages (SHIPPED, DEPLOY_RESULT, DIGEST)
// through the backend the config names: Mailbox, a JSON webhook, or nowhere.
package notify

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
)

// Backend names.
const (
	Mailbox = "mailbox"
	Webhook = "webhook"
	None    = "none"
)

// Config picks the backend. An empty Backend means Mailbox.
type Config struct {
	Backend    string `yaml:"backend,omitempty"`
	WebhookURL string `yaml:"webhook_url,omitempty"`
}

// Message is one notification. With no To, Mailbox delivers it to the roles
// its type is routed to.
type Message struct {
	Type string   `json:"type"`
	To   []string `json:"to,omitempty"`
	Body any      `json:"body"`
}

// Notifier sends a message and returns its id, or "" when the backend has none.
type Notifier interface {
	Send(ctx context.Context, m Message) (string, error)
}

// Open returns the notifier cfg names. lookup finds Mailbox's URL when
// MAILBOX_URL is unset.
func Open(cfg Config, lookup func() (string, error)) (Notifier, error) {
	switch cfg.Backend {
	case "", Mailbox:
		return MailboxFromEnv(lookup)
	case Webhook:
		if cfg.WebhookURL == "" {
			return nil, errors.New("notifier webhook needs webhook_url")
		}
		return &WebhookNotifier{URL: cfg.WebhookURL}, nil
	case None:
		return Discard{}, nil
	}
	return nil, fmt.Errorf("unknown notifier backend %q (want mailbox, webhook or none)", cfg.Backend)
}

const (
	URLEnv   = "MAILBOX_URL"
	TokenEnv = "MAILBOX_TOKEN"
)

// ErrNoToken means MAILBOX_TOKEN is unset. The key names the sender, so
// nothing can be sent without one.
var ErrNoToken = errors.New(TokenEnv + " is unset; Mailbox needs an API key to know who is sending")

// MailboxNotifier posts to Mailbox's REST API as the owner of Token.
type MailboxNotifier struct {
	URL   string
	Token string
}

// MailboxFromEnv returns a notifier that authenticates with MAILBOX_TOKEN. It
// talks to MAILBOX_URL, or when that is unset to the URL lookup returns.
func MailboxFromEnv(lookup func() (string, error)) (*MailboxNotifier, error) {
	token := strings.TrimSpace(os.Getenv(TokenEnv))
	if token == "" {
		return nil, ErrNoToken
	}
	url := strings.TrimSpace(os.Getenv(URLEnv))
	if url == "" {
		var err error
		if url, err = lookup(); err != nil {
			return nil, fmt.Errorf("%s is unset and Mailbox's URL could not be found: %w", URLEnv, err)
		}
	}
	return &MailboxNotifier{URL: strings.TrimRight(url, "/"), Token: token}, nil
}

func (n *MailboxNotifier) Send(ctx context.Context, m Message) (string, error) {
	var out struct {
		MessageID string `json:"message_id"`
	}
	err := postJSON(ctx, n.URL+"/v1/messages", map[string]string{"Authorization": "Bearer " + n.Token}, m, &out)
	if err != nil {
		return "", fmt.Errorf("mailbox: %w", err)
	}
	return out.MessageID, nil
}

// FindWork reads the objectives linked to one native reference with GET
// /v1/work. It only reads; the key needs no role beyond its own address.
func (n *MailboxNotifier) FindWork(ctx context.Context, kind, ref string, out any) error {
	q := url.Values{"kind": {kind}, "ref": {ref}, "limit": {"100"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, n.URL+"/v1/work?"+q.Encode(), nil)
	if err != nil {
		return err
	}
	req.Header.Set("Accept", "application/json")
	req.Header.Set("Authorization", "Bearer "+n.Token)
	if err := do(req, out); err != nil {
		return fmt.Errorf("mailbox: %w", err)
	}
	return nil
}

// WebhookNotifier POSTs each message to URL as JSON.
type WebhookNotifier struct {
	URL string
}

func (n *WebhookNotifier) Send(ctx context.Context, m Message) (string, error) {
	if err := postJSON(ctx, n.URL, nil, m, nil); err != nil {
		return "", fmt.Errorf("webhook: %w", err)
	}
	return "", nil
}

// Discard sends nothing.
type Discard struct{}

func (Discard) Send(context.Context, Message) (string, error) { return "", nil }

func postJSON(ctx context.Context, url string, headers map[string]string, in, out any) error {
	body, err := json.Marshal(in)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	for k, v := range headers {
		req.Header.Set(k, v)
	}
	return do(req, out)
}

func do(req *http.Request, out any) error {
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
		msg := strings.TrimSpace(string(raw))
		var e struct {
			Error string `json:"error"`
		}
		if json.Unmarshal(raw, &e) == nil && e.Error != "" {
			msg = e.Error
		}
		return fmt.Errorf("%d %s: %s", resp.StatusCode, http.StatusText(resp.StatusCode), msg)
	}
	if out == nil {
		return nil
	}
	return json.NewDecoder(resp.Body).Decode(out)
}
