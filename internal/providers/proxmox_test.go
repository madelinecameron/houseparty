package providers

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

const stubResources = `{"data":[
	{"vmid":9100,"name":"example-subnet-router","type":"lxc","node":"pve-fixture","status":"running","template":0},
	{"vmid":9108,"name":"example-workstation","type":"qemu","node":"pve-fixture","status":"running","template":0},
	{"vmid":9112,"name":"vm-template-v2","type":"qemu","node":"pve-fixture","status":"stopped","template":1},
	{"vmid":9109,"name":"vm-template-v1","type":"qemu","node":"pve-fixture","status":"stopped","template":1}]}`

func newProxmoxStub(t *testing.T) *Proxmox {
	t.Helper()
	stub := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet {
			t.Errorf("unexpected %s", r.Method)
			w.WriteHeader(http.StatusMethodNotAllowed)
			return
		}
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, "/api2/json")

		switch {
		case path == "/cluster/resources":
			io.WriteString(w, stubResources)
		default:
			t.Errorf("unexpected GET %s", path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(stub.Close)

	p := &Proxmox{BaseURL: stub.URL, TokenID: "operator@pve!inventory", Token: "uuid", Node: "pve-fixture"}
	if err := p.dial(); err != nil {
		t.Fatalf("dial: %v", err)
	}
	return p
}

func TestProxmoxListExcludesTemplates(t *testing.T) {
	p := newProxmoxStub(t)
	got, err := p.List()
	if err != nil {
		t.Fatalf("List: %v", err)
	}
	if len(got) != 2 {
		t.Fatalf("List returned %d resources, want 2 (the two templates must not appear): %+v", len(got), got)
	}
	for _, r := range got {
		if r.Provider != "proxmox" || r.Kind != "server" {
			t.Errorf("resource %+v: want provider proxmox and kind server", r)
		}
		// Every guest prices from one slug; an unpriced one would report the
		// home fleet as an unknown monthly spend.
		if r.Size != "self-hosted" {
			t.Errorf("resource %s has size %q, want self-hosted", r.Name, r.Size)
		}
	}
}

func TestProxmoxFingerprintMustBeADigest(t *testing.T) {
	// A malformed pin must fail loudly at construction. Falling back to an
	// unverified connection would turn a typo into a silent downgrade.
	for _, bad := range []string{"nope", "D7:BA", strings.Repeat("z", 64)} {
		p := &Proxmox{BaseURL: "https://x:8006", TokenID: "a!b", Token: "c", Node: "n", Fingerprint: bad}
		if err := p.dial(); err == nil {
			t.Errorf("fingerprint %q was accepted, want an error", bad)
		}
	}
	good := &Proxmox{BaseURL: "https://x:8006", TokenID: "a!b", Token: "c", Node: "n",
		Fingerprint: "D7:BA:" + strings.Repeat("AB:", 29) + "CD"}
	if err := good.dial(); err != nil {
		t.Errorf("a colon-separated SHA-256 should be accepted: %v", err)
	}
}

func TestProxmoxAPIErrorKeepsTheBody(t *testing.T) {
	// Proxmox names the exact path and privilege in a permission failure, which
	// is the only thing that tells an operator which ACL to widen.
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		io.WriteString(w, `{"errors":{"path":"/vms/9122 Permission check failed"}}`)
	}))
	defer srv.Close()
	p := &Proxmox{BaseURL: srv.URL, TokenID: "a!b", Token: "c", Node: "n"}
	_ = p.dial()

	_, err := p.List()
	if err == nil {
		t.Fatal("a 403 must be an error")
	}
	if !strings.Contains(err.Error(), "Permission check failed") {
		t.Errorf("the body must survive into the message, got: %v", err)
	}
}
