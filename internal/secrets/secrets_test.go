package secrets

import (
	"encoding/json"
	"encoding/pem"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestEnvResolver(t *testing.T) {
	t.Setenv("HP_TEST_SECRET", "s3cr3t")
	r := &EnvResolver{}
	if !r.CanResolve("env://HP_TEST_SECRET") {
		t.Fatal("should resolve env scheme")
	}
	v, err := r.Resolve("env://HP_TEST_SECRET")
	if err != nil || v != "s3cr3t" {
		t.Fatalf("got %q, %v", v, err)
	}
	if _, err := r.Resolve("env://HP_MISSING_VAR"); err == nil {
		t.Fatal("expected error for missing var")
	}
}

func TestFileResolver(t *testing.T) {
	dir := t.TempDir()
	p := filepath.Join(dir, "secret")
	if err := os.WriteFile(p, []byte("filevalue\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	r := &FileResolver{}
	v, err := r.Resolve("file://" + p)
	if err != nil || v != "filevalue" {
		t.Fatalf("got %q, %v", v, err)
	}
}

func TestChainSelectsScheme(t *testing.T) {
	t.Setenv("HP_CHAIN", "ok")
	c := NewChain(&EnvResolver{}, &FileResolver{})
	if !c.CanResolve("env://HP_CHAIN") {
		t.Fatal("chain should resolve env")
	}
	v, err := c.Resolve("env://HP_CHAIN")
	if err != nil || v != "ok" {
		t.Fatalf("got %q, %v", v, err)
	}
	if _, err := c.Resolve("weird://x"); err == nil {
		t.Fatal("expected error for unknown scheme")
	}
}

func TestSchemesComeFromResolvers(t *testing.T) {
	want := []string{"env://", "file://", "op://", "render-env://", "vault://"}
	if got := Schemes(); !reflect.DeepEqual(got, want) {
		t.Fatalf("Schemes() = %v, want %v", got, want)
	}
	// Every advertised scheme must be one the default chain actually accepts,
	// which is the property the registry validator leans on.
	for _, s := range Schemes() {
		if !Default().CanResolve(s + "anything") {
			t.Errorf("scheme %q is advertised but the chain cannot resolve it", s)
		}
	}
}

// vaultServer stands in for Vault, serving one secret at one KV path.
func vaultServer(t *testing.T, wantPath string, data map[string]any) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("X-Vault-Token") != "test-token" {
			w.WriteHeader(http.StatusForbidden)
			return
		}
		if r.URL.Path != wantPath {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	t.Cleanup(srv.Close)
	t.Setenv("VAULT_ADDR", srv.URL)
	t.Setenv("VAULT_TOKEN", "test-token")
	return srv
}

func TestVaultResolverKVv2(t *testing.T) {
	vaultServer(t, "/v1/secret/data/acme/prod/db", map[string]any{
		"data":     map[string]any{"password": "hunter2", "port": 5432, "tls": true},
		"metadata": map[string]any{"version": 3},
	})

	r := &VaultResolver{}
	if !r.CanResolve("vault://secret/acme/prod/db#password") {
		t.Fatal("should resolve vault scheme")
	}
	v, err := r.Resolve("vault://secret/acme/prod/db#password")
	if err != nil || v != "hunter2" {
		t.Fatalf("got %q, %v", v, err)
	}
	// Numbers must not round-trip through float64.
	if v, err := r.Resolve("vault://secret/acme/prod/db#port"); err != nil || v != "5432" {
		t.Fatalf("port = %q, %v", v, err)
	}
	if v, err := r.Resolve("vault://secret/acme/prod/db#tls"); err != nil || v != "true" {
		t.Fatalf("tls = %q, %v", v, err)
	}
}

func TestVaultResolverFallsBackToKVv1(t *testing.T) {
	// No /data/ segment: only the v1 path answers, so the v2 attempt 404s first.
	vaultServer(t, "/v1/kv/legacy/api", map[string]any{"token": "v1value"})

	v, err := (&VaultResolver{}).Resolve("vault://kv/legacy/api#token")
	if err != nil || v != "v1value" {
		t.Fatalf("got %q, %v", v, err)
	}
}

func TestVaultResolverMissingFieldListsWhatExists(t *testing.T) {
	vaultServer(t, "/v1/secret/data/app", map[string]any{
		"data": map[string]any{"username": "u", "password": "p"},
	})

	_, err := (&VaultResolver{}).Resolve("vault://secret/app#apikey")
	if err == nil {
		t.Fatal("expected an error for a missing field")
	}
	if !strings.Contains(err.Error(), "password, username") {
		t.Fatalf("error should list the available fields, got: %v", err)
	}
}

func TestVaultResolverMissingSecret(t *testing.T) {
	vaultServer(t, "/v1/secret/data/exists", map[string]any{"data": map[string]any{"k": "v"}})

	_, err := (&VaultResolver{}).Resolve("vault://secret/absent#k")
	if err == nil || !strings.Contains(err.Error(), "no secret at") {
		t.Fatalf("expected a not-found error, got: %v", err)
	}
}

func TestVaultResolverMalformedPointers(t *testing.T) {
	for _, p := range []string{
		"vault://secret/app",   // no field
		"vault://secret/app#",  // empty field
		"vault://secret#field", // no path under the mount
		"vault://#field",       // no mount
	} {
		if _, err := (&VaultResolver{}).Resolve(p); err == nil {
			t.Errorf("%q should be rejected as malformed", p)
		}
	}
}

func TestVaultResolverNeedsAddr(t *testing.T) {
	t.Setenv("VAULT_ADDR", "")
	t.Setenv("VAULT_TOKEN", "test-token")
	_, err := (&VaultResolver{}).Resolve("vault://secret/app#k")
	if err == nil || !strings.Contains(err.Error(), "VAULT_ADDR") {
		t.Fatalf("expected a VAULT_ADDR error, got: %v", err)
	}
}

func TestMask(t *testing.T) {
	if m := Mask("abc"); m != "•••" {
		t.Fatalf("short mask = %q", m)
	}
	long := Mask("postgres://user:pass@host/db")
	if strings.Contains(long, "pass") {
		t.Fatalf("mask leaked content: %q", long)
	}
	if !strings.HasPrefix(long, "po") {
		t.Fatalf("mask should keep a hint: %q", long)
	}
}

func TestVaultResolverTrustsVaultCACert(t *testing.T) {
	srv := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{"data": map[string]any{"key": "v"}}})
	}))
	t.Cleanup(srv.Close)
	t.Setenv("VAULT_ADDR", srv.URL)
	t.Setenv("VAULT_TOKEN", "t")

	if _, err := vaultSecret("secret", "app", "key"); err == nil {
		t.Fatal("an untrusted server certificate must be rejected")
	}

	ca := filepath.Join(t.TempDir(), "ca.crt")
	block := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: srv.Certificate().Raw})
	if err := os.WriteFile(ca, block, 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("VAULT_CACERT", ca)
	v, err := vaultSecret("secret", "app", "key")
	if err != nil || v != "v" {
		t.Fatalf("got %q, %v", v, err)
	}

	t.Setenv("VAULT_CACERT", filepath.Join(t.TempDir(), "missing.crt"))
	if _, err := vaultSecret("secret", "app", "key"); err == nil || !strings.Contains(err.Error(), "VAULT_CACERT") {
		t.Fatalf("a missing bundle must name VAULT_CACERT, got %v", err)
	}
}
