// Package tskey mints the single-use key a new box joins the tailnet with,
// using a Tailscale OAuth client that may only create keys.
package tskey

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// API is a var so tests can point the client at a local server.
var API = "https://api.tailscale.com"

// Minter holds the OAuth client credentials.
type Minter struct {
	ClientID     string
	ClientSecret string
	// Tailnet is the tailnet name, or "-" for the client's own.
	Tailnet string
}

var client = &http.Client{Timeout: 20 * time.Second}

func (m Minter) token(ctx context.Context) (string, error) {
	form := url.Values{"client_id": {m.ClientID}, "client_secret": {m.ClientSecret}, "grant_type": {"client_credentials"}}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, API+"/api/v2/oauth/token", strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		AccessToken string `json:"access_token"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != http.StatusOK || out.AccessToken == "" {
		return "", fmt.Errorf("tailscale oauth: %s", resp.Status)
	}
	return out.AccessToken, nil
}

// AuthKey mints a pre-authorized, single-use key with tags that expires in an
// hour: long enough for a provision, useless after it.
func (m Minter) AuthKey(ctx context.Context, tags []string, description string) (string, error) {
	if len(tags) == 0 {
		return "", fmt.Errorf("a box must join with at least one tag")
	}
	tok, err := m.token(ctx)
	if err != nil {
		return "", err
	}
	tailnet := m.Tailnet
	if tailnet == "" {
		tailnet = "-"
	}
	body, err := json.Marshal(map[string]any{
		"capabilities": map[string]any{"devices": map[string]any{"create": map[string]any{
			"reusable": false, "ephemeral": false, "preauthorized": true, "tags": tags,
		}}},
		"expirySeconds": 3600,
		"description":   description,
	})
	if err != nil {
		return "", err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, API+"/api/v2/tailnet/"+url.PathEscape(tailnet)+"/keys", bytes.NewReader(body))
	if err != nil {
		return "", err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Content-Type", "application/json")
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var out struct {
		Key     string `json:"key"`
		Message string `json:"message"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil || resp.StatusCode != http.StatusOK || out.Key == "" {
		return "", fmt.Errorf("tailscale: minting a key for %s: %s %s", strings.Join(tags, ","), resp.Status, out.Message)
	}
	return out.Key, nil
}
