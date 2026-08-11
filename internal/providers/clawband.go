package providers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"
	"strings"
	"sync/atomic"
)

// Clawband reads provider inventory through a Clawband execution gateway
// instead of calling the provider directly.
//
// houseparty never holds a provider credential: the gateway stores the key
// encrypted and the key houseparty authenticates with carries a tool allowlist,
// so a key permitted only `vultr.list_instances` cannot delete an instance even
// though the underlying Vultr credential could. That matters most for Vultr,
// which offers no read-only API key of its own — the scope has to be enforced
// outside the provider or not at all.
//
// Nothing here is configured per provider. The gateway already knows which
// accounts a key may reach, and `tools/list` returns exactly that, so houseparty
// asks rather than being told. This also means a key holding two accounts for
// the same provider is read from both: naming one account in config would have
// silently halved the inventory, and a half inventory reads as "these resources
// do not exist" rather than "I did not look".
type Clawband struct {
	BaseURL string
	Token   string

	provider string              // "vultr" | "hetzner" | "render"
	tools    map[string][]string // capability id -> tool names (one per account)
}

func (c Clawband) Name() string { return c.provider }

// clawbandCapabilities is what houseparty needs from each provider. Read-only
// by construction: a gateway key granting exactly these can enumerate the fleet
// and nothing else.
var clawbandCapabilities = map[string][]string{
	"hetzner": {"hetzner.list_servers"},
	"vultr":   {"vultr.list_instances"},
	"render":  {"render.list_services", "render.list_postgres"},
}

var clawbandParams = map[string]map[string]any{
	"hetzner.list_servers": {"per_page": 50},
	"vultr.list_instances": {"per_page": 100},
	"render.list_services": {"limit": 100},
	"render.list_postgres": {"limit": 100},
}

// DetectClawband asks the gateway which providers this key can read and returns
// a Provider for each. Providers the key cannot reach are simply absent, which
// is the honest answer: houseparty has no way to see them.
func DetectClawband(baseURL, token string) ([]Provider, error) {
	names, err := clawbandListTools(baseURL, token)
	if err != nil {
		return nil, err
	}

	var out []Provider
	for _, provider := range []string{"hetzner", "vultr", "render"} {
		tools := map[string][]string{}
		for _, capability := range clawbandCapabilities[provider] {
			// Tool names are `<slugged-capability>__<slugged-account-label>`,
			// one per account the key can reach.
			prefix := clawbandSlug(capability) + "__"
			for _, n := range names {
				if strings.HasPrefix(n, prefix) {
					tools[capability] = append(tools[capability], n)
				}
			}
		}
		// A provider is only usable if its primary listing is granted. Render's
		// postgres listing is optional, matching the direct transport, where it
		// is best-effort.
		if len(tools[clawbandCapabilities[provider][0]]) == 0 {
			continue
		}
		out = append(out, &Clawband{BaseURL: baseURL, Token: token, provider: provider, tools: tools})
	}
	return out, nil
}

// List enumerates this provider across every account the key can reach. The
// connectors pass provider payloads through unchanged, so responses decode into
// the same types the direct transport uses and share their mappers.
func (c Clawband) List() ([]Resource, error) {
	var out []Resource
	switch c.provider {
	case "vultr":
		for _, tool := range c.tools["vultr.list_instances"] {
			var body vultrInstances
			if err := c.call(tool, "vultr.list_instances", &body); err != nil {
				return nil, err
			}
			out = append(out, body.resources()...)
		}
	case "hetzner":
		for _, tool := range c.tools["hetzner.list_servers"] {
			var body hetznerServers
			if err := c.call(tool, "hetzner.list_servers", &body); err != nil {
				return nil, err
			}
			out = append(out, body.resources()...)
		}
	case "render":
		for _, tool := range c.tools["render.list_services"] {
			var body renderServices
			if err := c.call(tool, "render.list_services", &body); err != nil {
				return nil, err
			}
			out = append(out, body.resources()...)
		}
		for _, tool := range c.tools["render.list_postgres"] {
			var body renderPostgres
			if err := c.call(tool, "render.list_postgres", &body); err != nil {
				// Best-effort, matching the direct transport.
				continue
			}
			out = append(out, body.resources()...)
		}
	default:
		return nil, fmt.Errorf("clawband: no capability mapping for provider %q", c.provider)
	}
	return out, nil
}

// --- MCP transport -----------------------------------------------------------

var clawbandRPCID int64

type rpcEnvelope struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// rpc performs one JSON-RPC call against the gateway's /mcp endpoint.
func clawbandRPC(baseURL, token, method string, params any, out any) error {
	if token == "" {
		return fmt.Errorf("clawband: no token")
	}
	if baseURL == "" {
		return fmt.Errorf("clawband: no base URL")
	}
	body, err := json.Marshal(map[string]any{
		"jsonrpc": "2.0",
		"id":      atomic.AddInt64(&clawbandRPCID, 1),
		"method":  method,
		"params":  params,
	})
	if err != nil {
		return err
	}

	req, err := http.NewRequest("POST", strings.TrimSuffix(baseURL, "/")+"/mcp", bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("clawband: %s: %w", method, err)
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("clawband: %s: %s: %s", method, resp.Status, clawbandTruncate(string(raw), 300))
	}

	var env rpcEnvelope
	if err := json.Unmarshal(raw, &env); err != nil {
		return fmt.Errorf("clawband: %s: decode: %w", method, err)
	}
	if env.Error != nil {
		return fmt.Errorf("clawband: %s: %s", method, env.Error.Message)
	}
	return json.Unmarshal(env.Result, out)
}

// clawbandListTools returns the tool names this key is permitted to call.
func clawbandListTools(baseURL, token string) ([]string, error) {
	var res struct {
		Tools []struct {
			Name string `json:"name"`
		} `json:"tools"`
	}
	if err := clawbandRPC(baseURL, token, "tools/list", map[string]any{}, &res); err != nil {
		return nil, err
	}
	names := make([]string, 0, len(res.Tools))
	for _, t := range res.Tools {
		names = append(names, t.Name)
	}
	return names, nil
}

// call invokes one tool and decodes its payload into out. Results come back as
// MCP content blocks, with the provider payload as JSON text inside the first.
func (c Clawband) call(tool, capability string, out any) error {
	var res struct {
		Content []struct {
			Type string `json:"type"`
			Text string `json:"text"`
		} `json:"content"`
		IsError bool `json:"isError"`
	}
	err := clawbandRPC(c.BaseURL, c.Token, "tools/call", map[string]any{
		"name":      tool,
		"arguments": clawbandParams[capability],
	}, &res)
	if err != nil {
		return err
	}
	if len(res.Content) == 0 {
		return fmt.Errorf("clawband: %s: empty response", tool)
	}
	// An error result carries a human message, not a payload. Decoding it as
	// one would yield an empty inventory, which reads as "nothing exists"
	// rather than "the call failed" — and `cost` would report no spend.
	if res.IsError {
		return fmt.Errorf("clawband: %s: %s", tool, clawbandTruncate(res.Content[0].Text, 300))
	}
	return json.Unmarshal([]byte(res.Content[0].Text), out)
}

// clawbandSlug mirrors the gateway's tool-name slugging: non-alphanumerics
// become underscores, and runs are collapsed.
var clawbandNonAlnum = regexp.MustCompile(`[^a-zA-Z0-9_-]+`)

func clawbandSlug(s string) string {
	s = clawbandNonAlnum.ReplaceAllString(s, "_")
	for strings.Contains(s, "__") {
		s = strings.ReplaceAll(s, "__", "_")
	}
	return s
}

func clawbandTruncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
