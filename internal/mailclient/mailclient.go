// Package mailclient sends one message to mailbox over its HTTP MCP endpoint.
//
// Hand-rolled against net/http rather than pulling in the MCP SDK, because
// houseparty has two dependencies on purpose and this needs three calls:
// initialize, initialized, and one tools/call. The SDK would bring a session
// manager, a transport abstraction and a notification pump to do that.
//
// Sending over HTTP rather than through mailbox's Go client is not a shortcut
// either — the Go client takes a database pool, which would mean every machine
// running houseparty held Postgres credentials for the mail store. The HTTP
// endpoint exists precisely so a caller only needs to say who it is.
package mailclient

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"strings"
	"time"
)

// CallerHeader names the sender. mailbox rejects a request without a valid,
// non-role address rather than falling back to its own identity.
const CallerHeader = "X-Workplace-Protocols-Agent"

// Client talks to one mailbox endpoint as one sender.
type Client struct {
	endpoint string
	sender   string
	http     *http.Client

	session string
	nextID  int
}

// New returns a client. Nothing is sent until Send is called.
func New(endpoint, sender string) *Client {
	return &Client{
		endpoint: strings.TrimRight(endpoint, "/"),
		sender:   sender,
		http:     &http.Client{Timeout: 30 * time.Second},
	}
}

type rpcRequest struct {
	JSONRPC string `json:"jsonrpc"`
	ID      int    `json:"id,omitempty"`
	Method  string `json:"method"`
	Params  any    `json:"params,omitempty"`
}

type rpcResponse struct {
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

type toolResult struct {
	IsError bool `json:"isError"`
	Content []struct {
		Type string `json:"type"`
		Text string `json:"text"`
	} `json:"content"`
}

// Send delivers one typed message and returns mailbox's reply text.
func (c *Client) Send(ctx context.Context, to []string, msgType string, body any) (string, error) {
	if err := c.handshake(ctx); err != nil {
		return "", err
	}

	raw, err := c.call(ctx, "tools/call", map[string]any{
		"name": "mail_send",
		"arguments": map[string]any{
			"to":   to,
			"type": msgType,
			"body": body,
		},
	})
	if err != nil {
		return "", err
	}

	var res toolResult
	if err := json.Unmarshal(raw, &res); err != nil {
		return "", fmt.Errorf("mailbox: decoding reply: %w", err)
	}
	text := ""
	for _, part := range res.Content {
		if part.Type == "text" {
			text = part.Text
			break
		}
	}
	if res.IsError {
		// The store validates bodies against the catalogue, so this is usually
		// a schema complaint naming the exact field. Pass it through unchanged.
		return "", fmt.Errorf("mailbox refused the message: %s", text)
	}
	return text, nil
}

// handshake opens a session, once per client.
func (c *Client) handshake(ctx context.Context) error {
	if c.session != "" {
		return nil
	}
	if _, err := c.call(ctx, "initialize", map[string]any{
		"protocolVersion": "2024-11-05",
		"capabilities":    map[string]any{},
		"clientInfo":      map[string]any{"name": "houseparty", "version": "1"},
	}); err != nil {
		return err
	}
	// A notification: no id, and no response to wait for.
	return c.notify(ctx, "notifications/initialized")
}

func (c *Client) notify(ctx context.Context, method string) error {
	_, err := c.do(ctx, rpcRequest{JSONRPC: "2.0", Method: method}, false)
	return err
}

func (c *Client) call(ctx context.Context, method string, params any) (json.RawMessage, error) {
	c.nextID++
	return c.do(ctx, rpcRequest{JSONRPC: "2.0", ID: c.nextID, Method: method, Params: params}, true)
}

func (c *Client) do(ctx context.Context, rpc rpcRequest, wantResult bool) (json.RawMessage, error) {
	payload, err := json.Marshal(rpc)
	if err != nil {
		return nil, err
	}

	req, err := http.NewRequestWithContext(ctx, http.MethodPost, c.endpoint, bytes.NewReader(payload))
	if err != nil {
		return nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	// Both are required: the endpoint may answer either as plain JSON or as a
	// single SSE event, and it chooses based on what the caller will accept.
	req.Header.Set("Accept", "application/json, text/event-stream")
	req.Header.Set(CallerHeader, c.sender)
	if c.session != "" {
		req.Header.Set("Mcp-Session-Id", c.session)
	}

	resp, err := c.http.Do(req)
	if err != nil {
		return nil, fmt.Errorf("mailbox: %s: %w", rpc.Method, err)
	}
	defer resp.Body.Close()
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))

	if id := resp.Header.Get("Mcp-Session-Id"); id != "" {
		c.session = id
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("mailbox: %s: HTTP %d: %s", rpc.Method, resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	if !wantResult {
		return nil, nil
	}

	var out rpcResponse
	if err := json.Unmarshal(payloadOf(raw), &out); err != nil {
		return nil, fmt.Errorf("mailbox: %s: decoding response: %w", rpc.Method, err)
	}
	if out.Error != nil {
		return nil, fmt.Errorf("mailbox: %s: %s", rpc.Method, out.Error.Message)
	}
	return out.Result, nil
}

// payloadOf pulls the JSON body out of a response that may be a bare object or
// a server-sent event. An SSE frame carries the same JSON behind a "data: "
// prefix; treating the whole frame as JSON is the failure this avoids.
func payloadOf(raw []byte) []byte {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) > 0 && trimmed[0] == '{' {
		return trimmed
	}
	for _, line := range bytes.Split(trimmed, []byte("\n")) {
		if after, ok := bytes.CutPrefix(bytes.TrimSpace(line), []byte("data: ")); ok {
			return bytes.TrimSpace(after)
		}
	}
	return trimmed
}
