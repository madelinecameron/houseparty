package secrets

import (
	"bytes"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"
)

// vaultSecret reads one field from a HashiCorp Vault KV secret. Kept minimal
// (stdlib only) and self-contained, the same way renderEnvVar is: a single GET
// does not justify the Vault SDK.
//
// KV v2 is tried first (/v1/<mount>/data/<path>, the default engine since Vault
// 0.10) and KV v1 (/v1/<mount>/<path>) on a 404, so a pointer never has to
// encode which version a mount happens to be. Which URL answered is what
// decides how the response is unwrapped — the two shapes are not guessed at.
func vaultSecret(mount, path, field string) (string, error) {
	addr := strings.TrimRight(os.Getenv("VAULT_ADDR"), "/")
	if addr == "" {
		return "", fmt.Errorf("VAULT_ADDR not set; needed to resolve vault://%s/%s#%s", mount, path, field)
	}
	token, err := vaultToken()
	if err != nil {
		return "", err
	}

	kvV2 := true
	body, status, err := vaultGet(addr, token, escapePath(mount)+"/data/"+escapePath(path))
	if err != nil {
		return "", err
	}
	if status == http.StatusNotFound {
		kvV2 = false
		if body, status, err = vaultGet(addr, token, escapePath(mount)+"/"+escapePath(path)); err != nil {
			return "", err
		}
	}

	switch status {
	case http.StatusOK:
	case http.StatusNotFound:
		return "", fmt.Errorf("vault: no secret at %s/%s", mount, path)
	case http.StatusForbidden:
		return "", fmt.Errorf("vault: permission denied reading %s/%s — check the token's policy", mount, path)
	case http.StatusUnauthorized:
		return "", fmt.Errorf("vault: token rejected reading %s/%s — it may have expired, run `vault login`", mount, path)
	default:
		return "", fmt.Errorf("vault: reading %s/%s: %s", mount, path, http.StatusText(status))
	}

	fields := body.Data
	if kvV2 {
		inner, ok := body.Data["data"].(map[string]any)
		if !ok {
			return "", fmt.Errorf("vault: unexpected KV v2 response shape for %s/%s", mount, path)
		}
		fields = inner
	}

	v, ok := fields[field]
	if !ok {
		return "", fmt.Errorf("vault: secret %s/%s has no field %q (has: %s)", mount, path, field, strings.Join(sortedKeys(fields), ", "))
	}
	return vaultScalar(v, field)
}

type vaultResponse struct {
	Data map[string]any `json:"data"`
}

func vaultGet(addr, token, p string) (vaultResponse, int, error) {
	var out vaultResponse
	u := addr + "/v1/" + p
	req, err := http.NewRequest("GET", u, nil)
	if err != nil {
		return out, 0, err
	}
	req.Header.Set("X-Vault-Token", token)
	req.Header.Set("Accept", "application/json")
	if ns := os.Getenv("VAULT_NAMESPACE"); ns != "" {
		req.Header.Set("X-Vault-Namespace", ns)
	}

	client, err := vaultHTTPClient()
	if err != nil {
		return out, 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return out, 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return out, resp.StatusCode, nil
	}
	dec := json.NewDecoder(resp.Body)
	dec.UseNumber() // a numeric secret must round-trip exactly, not through float64
	if err := dec.Decode(&out); err != nil {
		return out, resp.StatusCode, fmt.Errorf("vault: decoding %s: %w", u, err)
	}
	return out, resp.StatusCode, nil
}

// VaultAPI sends one request to the Vault HTTP API as the operator, for the
// calls a KV read does not cover: policies and token creation. apiPath is
// relative to /v1/. It returns the decoded body, nil when Vault sent none, and
// the status; a non-2xx status is not an error here, so callers can tell a
// missing object from a refused one.
func VaultAPI(method, apiPath string, body any) (map[string]any, int, error) {
	addr := strings.TrimRight(os.Getenv("VAULT_ADDR"), "/")
	if addr == "" {
		return nil, 0, fmt.Errorf("VAULT_ADDR not set; needed for vault %s %s", method, apiPath)
	}
	token, err := vaultToken()
	if err != nil {
		return nil, 0, err
	}
	var reqBody io.Reader = http.NoBody
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, 0, err
		}
		reqBody = bytes.NewReader(b)
	}
	req, err := http.NewRequest(method, addr+"/v1/"+strings.TrimLeft(apiPath, "/"), reqBody)
	if err != nil {
		return nil, 0, err
	}
	req.Header.Set("X-Vault-Token", token)
	req.Header.Set("Content-Type", "application/json")
	if ns := os.Getenv("VAULT_NAMESPACE"); ns != "" {
		req.Header.Set("X-Vault-Namespace", ns)
	}
	client, err := vaultHTTPClient()
	if err != nil {
		return nil, 0, err
	}
	resp, err := client.Do(req)
	if err != nil {
		return nil, 0, err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(resp.Body)
	if err != nil {
		return nil, resp.StatusCode, err
	}
	if len(bytes.TrimSpace(raw)) == 0 {
		return nil, resp.StatusCode, nil
	}
	var out map[string]any
	if err := json.Unmarshal(raw, &out); err != nil {
		return nil, resp.StatusCode, fmt.Errorf("vault: decoding %s %s: %w", method, apiPath, err)
	}
	return out, resp.StatusCode, nil
}

// vaultHTTPClient trusts the CA bundle in VAULT_CACERT when it is set, as the
// vault CLI does. Go on macOS verifies against the keychain and has no
// environment override of its own, so a private Vault CA needs this.
func vaultHTTPClient() (*http.Client, error) {
	c := &http.Client{Timeout: 15 * time.Second}
	path := os.Getenv("VAULT_CACERT")
	if path == "" {
		return c, nil
	}
	pem, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("VAULT_CACERT: %w", err)
	}
	pool := x509.NewCertPool()
	if !pool.AppendCertsFromPEM(pem) {
		return nil, fmt.Errorf("VAULT_CACERT: no PEM certificate in %s", path)
	}
	c.Transport = &http.Transport{
		Proxy:           http.ProxyFromEnvironment,
		TLSClientConfig: &tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12},
	}
	return c, nil
}

// vaultToken prefers VAULT_TOKEN, then the file `vault login` writes.
func vaultToken() (string, error) {
	if t := os.Getenv("VAULT_TOKEN"); t != "" {
		return t, nil
	}
	if home, err := os.UserHomeDir(); err == nil {
		if b, err := os.ReadFile(filepath.Join(home, ".vault-token")); err == nil {
			if t := strings.TrimSpace(string(b)); t != "" {
				return t, nil
			}
		}
	}
	return "", fmt.Errorf("no vault token: set VAULT_TOKEN or run `vault login`")
}

func vaultScalar(v any, field string) (string, error) {
	switch t := v.(type) {
	case string:
		return t, nil
	case json.Number:
		return t.String(), nil
	case bool:
		return strconv.FormatBool(t), nil
	default:
		return "", fmt.Errorf("vault: field %q is not a scalar", field)
	}
}

func escapePath(p string) string {
	parts := strings.Split(p, "/")
	for i, s := range parts {
		parts[i] = url.PathEscape(s)
	}
	return strings.Join(parts, "/")
}

func sortedKeys(m map[string]any) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}
