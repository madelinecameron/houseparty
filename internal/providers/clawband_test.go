package providers

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"
)

// stubGateway stands in for Clawband's /mcp endpoint: it advertises a set of
// tool names and answers tools/call with a canned payload per tool.
type stubGateway struct {
	tools   []string          // what tools/list advertises
	results map[string]string // tool name -> raw provider payload JSON
	errors  map[string]string // tool name -> error message (isError: true)

	called []string
	auth   string
}

func (g *stubGateway) server(t *testing.T) *httptest.Server {
	t.Helper()
	return httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/mcp" {
			t.Errorf("unexpected path %q", r.URL.Path)
		}
		g.auth = r.Header.Get("Authorization")

		raw, _ := io.ReadAll(r.Body)
		var req struct {
			ID     int    `json:"id"`
			Method string `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		json.Unmarshal(raw, &req)

		var result any
		switch req.Method {
		case "tools/list":
			tools := make([]map[string]string, 0, len(g.tools))
			for _, n := range g.tools {
				tools = append(tools, map[string]string{"name": n})
			}
			result = map[string]any{"tools": tools}
		case "tools/call":
			g.called = append(g.called, req.Params.Name)
			if msg, bad := g.errors[req.Params.Name]; bad {
				result = map[string]any{
					"content": []map[string]string{{"type": "text", "text": msg}},
					"isError": true,
				}
			} else {
				result = map[string]any{
					"content": []map[string]string{{"type": "text", "text": g.results[req.Params.Name]}},
					"isError": false,
				}
			}
		}
		json.NewEncoder(w).Encode(map[string]any{"jsonrpc": "2.0", "id": req.ID, "result": result})
	}))
}

// Discovery must come from the key's grants, not from configuration: a key
// granted only vultr yields only vultr.
func TestClawbandDiscoversOnlyGrantedProviders(t *testing.T) {
	g := &stubGateway{tools: []string{
		"vultr_list_instances__globex",
		"gmail_read_subjects__globex", // unrelated grant, must be ignored
	}}
	srv := g.server(t)
	defer srv.Close()

	got, err := DetectClawband(srv.URL, "k")
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 1 || got[0].Name() != "vultr" {
		var names []string
		for _, p := range got {
			names = append(names, p.Name())
		}
		t.Fatalf("discovered %v, want just vultr", names)
	}
	if g.auth != "Bearer k" {
		t.Errorf("auth = %q", g.auth)
	}
}

// A key holding two accounts for one provider must be read from both. Reading
// one would silently halve the inventory, and a half inventory reads as
// "these resources do not exist" rather than "I did not look".
func TestClawbandReadsEveryAccountForAProvider(t *testing.T) {
	g := &stubGateway{
		tools: []string{
			"vultr_list_instances__globex",
			"vultr_list_instances__acme",
		},
		results: map[string]string{
			"vultr_list_instances__globex": `{"instances":[{"id":"a1","label":"personal-box","status":"active","region":"ewr","main_ip":"203.0.113.31","plan":"vc2-1c-1gb"}]}`,
			"vultr_list_instances__acme":   `{"instances":[{"id":"b1","label":"work-box","status":"active","region":"lax","main_ip":"203.0.113.32","plan":"vc2-2c-4gb"}]}`,
		},
	}
	srv := g.server(t)
	defer srv.Close()

	found, err := DetectClawband(srv.URL, "k")
	if err != nil || len(found) != 1 {
		t.Fatalf("discover: %v (%d providers)", err, len(found))
	}
	res, err := found[0].List()
	if err != nil {
		t.Fatal(err)
	}
	if len(res) != 2 {
		t.Fatalf("got %d resources, want both accounts merged: %+v", len(res), res)
	}
	seen := map[string]bool{}
	for _, r := range res {
		seen[r.ID] = true
		if r.Provider != "vultr" {
			t.Errorf("provider = %q", r.Provider)
		}
	}
	if !seen["a1"] || !seen["b1"] {
		t.Errorf("missing an account's resources: %+v", res)
	}
	if len(g.called) != 2 {
		t.Errorf("called %v, want both account tools", g.called)
	}
}

// The gateway passes provider payloads through unchanged, so a Clawband-backed
// provider must produce exactly what the direct transport would from the same
// bytes. If that stops being true, status and cost silently change meaning.
func TestClawbandMapsIdenticallyToDirect(t *testing.T) {
	payload := `{"instances":[
		{"id":"v1","label":"acme-internal-api","status":"active","region":"ewr","main_ip":"203.0.113.41","plan":"vc2-1c-1gb"},
		{"id":"v2","label":"","hostname":"fallback-host","status":"stopped","region":"lax","main_ip":"203.0.113.44","plan":"vc2-2c-4gb"}
	]}`
	g := &stubGateway{
		tools:   []string{"vultr_list_instances__acct"},
		results: map[string]string{"vultr_list_instances__acct": payload},
	}
	srv := g.server(t)
	defer srv.Close()

	found, _ := DetectClawband(srv.URL, "k")
	got, err := found[0].List()
	if err != nil {
		t.Fatal(err)
	}

	var direct vultrInstances
	if err := json.Unmarshal([]byte(payload), &direct); err != nil {
		t.Fatal(err)
	}
	want := direct.resources()

	if len(got) != len(want) {
		t.Fatalf("got %d, want %d", len(got), len(want))
	}
	for i := range got {
		if got[i] != want[i] {
			t.Errorf("resource %d:\n got %+v\nwant %+v", i, got[i], want[i])
		}
	}
	if got[1].Name != "fallback-host" {
		t.Errorf("label-empty fallback to hostname lost: %q", got[1].Name)
	}
}

// Render needs two capabilities; postgres is best-effort in the direct
// transport and must degrade the same way here rather than failing the listing.
func TestClawbandRenderDegradesWhenPostgresFails(t *testing.T) {
	g := &stubGateway{
		tools: []string{"render_list_services__globex", "render_list_postgres__globex"},
		results: map[string]string{
			"render_list_services__globex": `[{"service":{"id":"srv-1","name":"api","type":"web_service","region":"oregon"}}]`,
		},
		errors: map[string]string{"render_list_postgres__globex": "permission denied"},
	}
	srv := g.server(t)
	defer srv.Close()

	found, _ := DetectClawband(srv.URL, "k")
	got, err := found[0].List()
	if err != nil {
		t.Fatalf("a failed postgres listing must not fail the whole provider: %v", err)
	}
	if len(got) != 1 || got[0].ID != "srv-1" {
		t.Errorf("services should still be returned: %+v", got)
	}
}

// An error result carries a message, not a payload. Decoding it as one would
// produce an empty inventory — which reads as "nothing exists" and would make
// cost report no spend and status report no drift.
func TestClawbandToolErrorIsNotAnEmptyInventory(t *testing.T) {
	g := &stubGateway{
		tools:  []string{"vultr_list_instances__acct"},
		errors: map[string]string{"vultr_list_instances__acct": "upstream 401"},
	}
	srv := g.server(t)
	defer srv.Close()

	found, _ := DetectClawband(srv.URL, "k")
	if _, err := found[0].List(); err == nil {
		t.Fatal("a tool error must surface, not present as an empty listing")
	}
}

func TestClawbandSlugMatchesGatewayNaming(t *testing.T) {
	if got := clawbandSlug("vultr.list_instances"); got != "vultr_list_instances" {
		t.Errorf("slug = %q", got)
	}
	if got := clawbandSlug("render.list_postgres"); got != "render_list_postgres" {
		t.Errorf("slug = %q", got)
	}
}
