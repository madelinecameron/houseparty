package secrets

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestVaultAPISendsJSONAndReturnsTheStatus(t *testing.T) {
	var gotMethod, gotPath string
	var gotBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Vault-Token") != "test-token" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		gotMethod, gotPath = r.Method, r.URL.Path
		_ = json.NewDecoder(r.Body).Decode(&gotBody)
		switch r.URL.Path {
		case "/v1/auth/token/create/dev-workers":
			_ = json.NewEncoder(w).Encode(map[string]any{"auth": map[string]any{"client_token": "hvs.x"}})
		case "/v1/sys/policies/acl/dev-worker-2":
			w.WriteHeader(http.StatusNoContent)
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("VAULT_ADDR", srv.URL)
	t.Setenv("VAULT_TOKEN", "test-token")

	out, status, err := VaultAPI(http.MethodPost, "auth/token/create/dev-workers", map[string]any{"period": "768h"})
	if err != nil || status != http.StatusOK {
		t.Fatalf("status %d, err %v", status, err)
	}
	if gotMethod != http.MethodPost || gotBody["period"] != "768h" {
		t.Fatalf("server saw %s %s %v", gotMethod, gotPath, gotBody)
	}
	if out["auth"].(map[string]any)["client_token"] != "hvs.x" {
		t.Fatalf("out = %v", out)
	}

	out, status, err = VaultAPI(http.MethodPut, "sys/policies/acl/dev-worker-2", map[string]string{"policy": "x"})
	if err != nil || status != http.StatusNoContent || out != nil {
		t.Fatalf("empty reply: out %v, status %d, err %v", out, status, err)
	}

	if _, status, err = VaultAPI(http.MethodGet, "sys/policies/acl/missing", nil); err != nil || status != http.StatusNotFound {
		t.Fatalf("missing policy: status %d, err %v", status, err)
	}
}
