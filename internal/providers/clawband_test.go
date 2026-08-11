package providers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// stubGateway stands in for Clawband. It records what houseparty sent and
// replies with the envelope the real gateway uses.
type stubGateway struct {
	capabilities []string
	idempotency  []string
	authHeader   string
	body         map[string]string // capability -> raw result JSON
	status       string            // job status to report; "" means SUCCEEDED
}

func (g *stubGateway) server(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/v1/actions:execute" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		g.authHeader = r.Header.Get("Authorization")
		g.idempotency = append(g.idempotency, r.Header.Get("Idempotency-Key"))

		raw, _ := io.ReadAll(r.Body)
		var req struct {
			Capability string `json:"capability"`
			Account    string `json:"integration_account_id"`
		}
		json.Unmarshal(raw, &req)
		g.capabilities = append(g.capabilities, req.Capability)

		status := g.status
		if status == "" {
			status = "SUCCEEDED"
		}
		result := g.body[req.Capability]
		if result == "" {
			result = "{}"
		}
		w.Header().Set("Content-Type", "application/json")
		w.Write([]byte(`{"job_id":"j1","status":"` + status + `","result":` + result + `}`))
	}))
}

// The connectors pass provider payloads through unchanged, so a Clawband-backed
// provider must produce exactly what the direct transport would from the same
// bytes. If that stops being true, cost/status silently change meaning.
func TestClawbandVultrMapsLikeDirect(t *testing.T) {
	payload := `{"instances":[
		{"id":"v1","label":"acme-internal-api","status":"active","region":"ewr","main_ip":"203.0.113.41","plan":"vc2-1c-1gb"},
		{"id":"v2","label":"","hostname":"fallback-host","status":"stopped","region":"lax","main_ip":"203.0.113.44","plan":"vc2-2c-4gb"}
	]}`
	g := &stubGateway{body: map[string]string{"vultr.list_instances": payload}}
	srv := g.server(t)
	defer srv.Close()

	got, err := Clawband{BaseURL: srv.URL, Token: "k", Provider: "vultr", AccountID: "acct"}.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}

	var direct vultrInstances
	if err := json.Unmarshal([]byte(payload), &direct); err != nil {
		t.Fatal(err)
	}
	want := direct.resources()

	if len(got) != len(want) {
		t.Fatalf("got %d resources, want %d", len(got), len(want))
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("resource %d:\n got %+v\nwant %+v", i, got[i], want[i])
		}
	}
	// The label-empty row must still fall back to hostname, as direct does.
	if got[1].Name != "fallback-host" {
		t.Errorf("name fallback lost: %q", got[1].Name)
	}
	if g.capabilities[0] != "vultr.list_instances" {
		t.Errorf("capability = %q", g.capabilities[0])
	}
	if g.authHeader != "Bearer k" {
		t.Errorf("auth header = %q", g.authHeader)
	}
}

// Render needs two calls, and postgres is best-effort in the direct transport;
// the gateway path must degrade the same way rather than failing the listing.
func TestClawbandRenderCallsBothAndDegrades(t *testing.T) {
	g := &stubGateway{body: map[string]string{
		"render.list_services": `[{"service":{"id":"srv-1","name":"api","type":"web_service","region":"oregon"}}]`,
		"render.list_postgres": `[{"postgres":{"id":"dpg-1","name":"db","status":"available","region":"oregon","plan":"starter"}}]`,
	}}
	srv := g.server(t)
	defer srv.Close()

	got, err := Clawband{BaseURL: srv.URL, Token: "k", Provider: "render", AccountID: "a"}.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("want service + postgres, got %d: %+v", len(got), got)
	}
	if len(g.capabilities) != 2 || g.capabilities[0] != "render.list_services" || g.capabilities[1] != "render.list_postgres" {
		t.Errorf("capabilities = %v", g.capabilities)
	}
}

// Every call needs a distinct idempotency key: the gateway caches responses
// against it, so a reused key would serve a stale inventory and make `status`
// report the past.
func TestClawbandUsesFreshIdempotencyKeys(t *testing.T) {
	g := &stubGateway{body: map[string]string{
		"render.list_services": `[]`,
		"render.list_postgres": `[]`,
	}}
	srv := g.server(t)
	defer srv.Close()

	if _, err := (Clawband{BaseURL: srv.URL, Token: "k", Provider: "render", AccountID: "a"}).List(); err != nil {
		t.Fatal(err)
	}
	if len(g.idempotency) != 2 {
		t.Fatalf("expected 2 calls, got %d", len(g.idempotency))
	}
	if g.idempotency[0] == "" || g.idempotency[1] == "" {
		t.Fatal("idempotency key must always be sent; the gateway requires it")
	}
	if g.idempotency[0] == g.idempotency[1] {
		t.Errorf("keys reused (%q) — the second call would replay the first's cached body", g.idempotency[0])
	}
}

// A failed job must be an error, not an empty inventory. Reporting zero
// resources would read as "nothing exists", which `cost` would then treat as
// having no spend and `status` as having no drift.
func TestClawbandFailedJobIsAnError(t *testing.T) {
	g := &stubGateway{status: "FAILED", body: map[string]string{"vultr.list_instances": `{"instances":[]}`}}
	srv := g.server(t)
	defer srv.Close()

	_, err := Clawband{BaseURL: srv.URL, Token: "k", Provider: "vultr", AccountID: "a"}.List()
	if err == nil {
		t.Fatal("a FAILED job must surface as an error, not an empty listing")
	}
}

func TestClawbandRequiresTokenAndAccount(t *testing.T) {
	if _, err := (Clawband{BaseURL: "http://x", Provider: "vultr", AccountID: "a"}).List(); err == nil {
		t.Error("missing token should error")
	}
	if _, err := (Clawband{BaseURL: "http://x", Token: "k", Provider: "vultr"}).List(); err == nil {
		t.Error("missing account id should error")
	}
	if _, err := (Clawband{BaseURL: "http://x", Token: "k", Provider: "nope", AccountID: "a"}).List(); err == nil {
		t.Error("unmapped provider should error")
	}
}
