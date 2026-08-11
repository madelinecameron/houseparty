package providers

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
)

// Clawband reads provider inventory through a Clawband execution gateway
// instead of calling the provider directly.
//
// The point is that houseparty never holds a provider credential. Clawband
// stores the key encrypted, and the key houseparty authenticates with carries a
// tool allowlist — so a key permitted only `vultr.list_instances` cannot delete
// an instance even though the underlying Vultr credential could. That matters
// most for Vultr, which offers no read-only API key of its own: the scope has
// to be enforced outside the provider or not at all.
//
// It costs a dependency: with the gateway unreachable, houseparty is blind
// rather than merely degraded. Detected() therefore keeps the direct-token path
// as a fallback rather than replacing it.
type Clawband struct {
	BaseURL   string // e.g. https://gateway.example.invalid
	Token     string // Clawband API key, NOT a provider credential
	Provider  string // "hetzner" | "vultr" | "render"
	AccountID string // Clawband integration_account_id for this provider
}

func (c Clawband) Name() string { return c.Provider }

// List asks the gateway for this provider's inventory. The connectors pass the
// provider payload through unchanged, so the responses decode into the same
// types the direct transport uses and share their mappers.
func (c Clawband) List() ([]Resource, error) {
	switch c.Provider {
	case "vultr":
		var body vultrInstances
		if err := c.execute("vultr.list_instances", map[string]any{"per_page": 100}, &body); err != nil {
			return nil, err
		}
		return body.resources(), nil

	case "hetzner":
		var body hetznerServers
		if err := c.execute("hetzner.list_servers", map[string]any{"per_page": 50}, &body); err != nil {
			return nil, err
		}
		return body.resources(), nil

	case "render":
		var services renderServices
		if err := c.execute("render.list_services", map[string]any{"limit": 100}, &services); err != nil {
			return nil, err
		}
		out := services.resources()
		var pg renderPostgres
		if err := c.execute("render.list_postgres", map[string]any{"limit": 100}, &pg); err != nil {
			// Best-effort, matching the direct transport: a services-only
			// result is still worth returning.
			return out, nil
		}
		return append(out, pg.resources()...), nil
	}
	return nil, fmt.Errorf("clawband: no capability mapping for provider %q", c.Provider)
}

// executeResponse is the envelope the gateway wraps every capability result in.
type executeResponse struct {
	JobID  string          `json:"job_id"`
	Status string          `json:"status"`
	Result json.RawMessage `json:"result"`
	Error  *struct {
		Code    string `json:"code"`
		Message string `json:"message"`
	} `json:"error"`
}

// execute calls one capability and decodes its result into out.
func (c Clawband) execute(capability string, params map[string]any, out any) error {
	if c.Token == "" {
		return fmt.Errorf("clawband: no token")
	}
	if c.AccountID == "" {
		return fmt.Errorf("clawband: no integration account id for %s", c.Provider)
	}

	payload, err := json.Marshal(map[string]any{
		"integration_account_id": c.AccountID,
		"capability":             capability,
		"parameters":             params,
	})
	if err != nil {
		return err
	}

	url := strings.TrimSuffix(c.BaseURL, "/") + "/v1/actions:execute"
	req, err := http.NewRequest("POST", url, bytes.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+c.Token)
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Accept", "application/json")
	// The gateway requires an idempotency key and caches the response against
	// it. These are reads whose whole purpose is to report current reality, so
	// the key is fresh per call — reusing one would serve a cached inventory
	// and quietly turn `status` into a report about the past.
	req.Header.Set("Idempotency-Key", newIdempotencyKey())

	resp, err := httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("clawband: %s: %w", capability, err)
	}
	defer resp.Body.Close()

	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("clawband: %s: %s: %s", capability, resp.Status, truncate(string(body), 400))
	}

	var env executeResponse
	if err := json.Unmarshal(body, &env); err != nil {
		return fmt.Errorf("clawband: %s: decode envelope: %w", capability, err)
	}
	if env.Error != nil {
		return fmt.Errorf("clawband: %s: %s: %s", capability, env.Error.Code, env.Error.Message)
	}
	// A job that did not succeed has no usable result; saying so beats
	// decoding an empty payload into an empty inventory, which would read as
	// "you have nothing" rather than "the call failed".
	if env.Status != "" && env.Status != "SUCCEEDED" {
		return fmt.Errorf("clawband: %s: job %s ended %s", capability, env.JobID, env.Status)
	}
	if len(env.Result) == 0 {
		return fmt.Errorf("clawband: %s: empty result", capability)
	}
	return json.Unmarshal(env.Result, out)
}

func newIdempotencyKey() string {
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		// Only reached if the system entropy source fails. A fixed key would
		// pin every later call to one cached response, so degrade to a value
		// that is at least unique per process start.
		return fmt.Sprintf("houseparty-%d", os.Getpid())
	}
	return "houseparty-" + hex.EncodeToString(b[:])
}

func truncate(s string, n int) string {
	if len(s) <= n {
		return s
	}
	return s[:n] + "…"
}
