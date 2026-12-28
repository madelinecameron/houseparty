package cli

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"

	"github.com/madelinecameron/houseparty/internal/providers"
)

// providerVault serves secret/infra/<provider> with api_key=vault-key, or answers
// every call with status when it is not 200. It counts the calls it gets.
func providerVault(t *testing.T, status int) *atomic.Int32 {
	t.Helper()
	var calls atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls.Add(1)
		if status != http.StatusOK {
			w.WriteHeader(status)
			return
		}
		switch r.URL.Path {
		case "/v1/secret/data/infra/vultr", "/v1/secret/data/infra/hetzner":
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": map[string]any{"api_key": "vault-key"}}})
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)
	t.Setenv("VAULT_ADDR", srv.URL)
	t.Setenv("VAULT_TOKEN", "test-token")
	return &calls
}

// noProviderEnv clears every credential providers.Detected reads.
func noProviderEnv(t *testing.T) {
	for _, k := range []string{"CLAWBAND_URL", "CLAWBAND_TOKEN", "HETZNER_TOKEN", "VULTR_API_KEY",
		"RENDER_API_KEY", "HOUSEPARTY_AWS_PROFILES", "PVE_URL", "PVE_TOKEN_ID", "PVE_NODE"} {
		t.Setenv(k, "")
	}
}

func TestFindProvisionerUsesTheEnvironmentBeforeVault(t *testing.T) {
	noProviderEnv(t)
	calls := providerVault(t, http.StatusOK)
	t.Setenv("VULTR_API_KEY", "env-key")
	prov, err := findProvisioner("vultr")
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := prov.(*providers.Vultr); !ok || v.Token != "env-key" {
		t.Fatalf("prov = %#v, want vultr with the env key", prov)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("Vault was called %d times with VULTR_API_KEY set", n)
	}
}

func TestFindProvisionerReadsVaultWhenTheVariableIsUnset(t *testing.T) {
	noProviderEnv(t)
	calls := providerVault(t, http.StatusOK)
	prov, err := findProvisioner("vultr")
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := prov.(*providers.Vultr); !ok || v.Token != "vault-key" {
		t.Fatalf("prov = %#v, want vultr with the Vault key", prov)
	}
	prov, err = findProvisioner("hetzner")
	if err != nil {
		t.Fatal(err)
	}
	if h, ok := prov.(*providers.Hetzner); !ok || h.Token != "vault-key" {
		t.Fatalf("prov = %#v, want hetzner with the Vault key", prov)
	}
	if calls.Load() == 0 {
		t.Fatal("Vault was not called")
	}
}

func TestFindProvisionerNamesBothWaysWhenVaultRefuses(t *testing.T) {
	noProviderEnv(t)
	providerVault(t, http.StatusForbidden)
	_, err := findProvisioner("vultr")
	if err == nil {
		t.Fatal("no error from a 403")
	}
	msg := err.Error()
	if !strings.HasPrefix(msg, `provider "vultr" has no credentials: set VULTR_API_KEY, or fix Vault: `) || !strings.Contains(msg, "permission denied") {
		t.Fatalf("err = %v", err)
	}
}

func TestFindProvisionerWithoutVaultAddr(t *testing.T) {
	noProviderEnv(t)
	t.Setenv("VAULT_ADDR", "")
	_, err := findProvisioner("hetzner")
	if err == nil || !strings.Contains(err.Error(), "set HETZNER_TOKEN, or fix Vault: ") || !strings.Contains(err.Error(), "VAULT_ADDR not set") {
		t.Fatalf("err = %v", err)
	}
}

func TestInitDryRunDoesNotReadVault(t *testing.T) {
	noProviderEnv(t)
	calls := providerVault(t, http.StatusOK)
	root := t.TempDir()
	ctx, out := initCtx(t, root)
	err := runInit(ctx, []string{"acme", "prod", "--provision", "vultr", "--out", filepath.Join(root, ".out")})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "would create vultr box") {
		t.Fatalf("output:\n%s", out)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("a dry run called Vault %d times", n)
	}
}

func TestDetectedDoesNotReadVault(t *testing.T) {
	noProviderEnv(t)
	calls := providerVault(t, http.StatusOK)
	active, _ := providers.Detected()
	for _, p := range active {
		if p.Name() == "vultr" || p.Name() == "hetzner" {
			t.Fatalf("Detected found %s with no variable set", p.Name())
		}
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("Detected called Vault %d times", n)
	}
}

// A gateway that grants vultr makes Detected skip VULTR_API_KEY, but the
// gateway cannot provision, so the variable must still win over Vault.
func TestFindProvisionerUsesTheVariableWhenTheGatewayGrantsTheProvider(t *testing.T) {
	noProviderEnv(t)
	calls := providerVault(t, http.StatusOK)
	gw := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var req struct {
			ID int `json:"id"`
		}
		_ = json.NewDecoder(r.Body).Decode(&req)
		_ = json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID,
			"result": map[string]any{"tools": []map[string]string{{"name": "vultr_list_instances__vultr_api_key"}}}})
	}))
	t.Cleanup(gw.Close)
	t.Setenv("CLAWBAND_URL", gw.URL)
	t.Setenv("CLAWBAND_TOKEN", "cb-token")
	t.Setenv("VULTR_API_KEY", "env-key")

	active, _ := providers.Detected()
	if len(active) == 0 || active[0].Name() != "vultr" {
		t.Fatalf("the stub gateway did not grant vultr: %v", active)
	}
	prov, err := findProvisioner("vultr")
	if err != nil {
		t.Fatal(err)
	}
	if v, ok := prov.(*providers.Vultr); !ok || v.Token != "env-key" {
		t.Fatalf("prov = %#v, want vultr with the env key", prov)
	}
	if n := calls.Load(); n != 0 {
		t.Fatalf("Vault was called %d times with VULTR_API_KEY set", n)
	}
}
