package providers

import (
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

// newProxmoxGuestStub serves /cluster/resources plus the two agent commands
// ReadGuests issues, and answers for one guest only — the running VM. The
// stopped one refuses the way a real node does, which is the case that must not
// become an error.
func newProxmoxGuestStub(t *testing.T) *Proxmox {
	t.Helper()
	const resources = `{"data":[
		{"vmid":9107,"name":"dev-example-blue","type":"qemu","node":"pve-fixture","status":"running","template":0},
		{"vmid":9108,"name":"example-workstation","type":"qemu","node":"pve-fixture","status":"stopped","template":0},
		{"vmid":9100,"name":"example-subnet-router","type":"lxc","node":"pve-fixture","status":"running","template":0},
		{"vmid":9112,"name":"vm-template-v2","type":"qemu","node":"pve-fixture","status":"stopped","template":1}]}`

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, "/api2/json")
		switch {
		case path == "/cluster/resources":
			io.WriteString(w, resources)
		case path == "/nodes/pve-fixture/qemu/9107/agent/get-host-name":
			io.WriteString(w, `{"data":{"result":{"host-name":"dev-example-blue"}}}`)
		case path == "/nodes/pve-fixture/qemu/9107/agent/network-get-interfaces":
			io.WriteString(w, `{"data":{"result":[
				{"name":"lo","ip-addresses":[{"ip-address-type":"ipv4","ip-address":"127.0.0.1"}]},
				{"name":"eth0","ip-addresses":[{"ip-address-type":"ipv4","ip-address":"192.0.2.21"}]},
				{"name":"tailscale0","ip-addresses":[
					{"ip-address-type":"ipv6","ip-address":"fd7a:115c:a1e0::1"},
					{"ip-address-type":"ipv4","ip-address":"100.127.255.1"}]}]}}`)
		case strings.HasPrefix(path, "/nodes/pve-fixture/qemu/9108/agent/"):
			t.Errorf("asked the agent on stopped guest 9108: %s", path)
		case strings.Contains(path, "/lxc/") || strings.HasPrefix(path, "/nodes/pve-fixture/qemu/9100/"):
			t.Errorf("asked the agent on container 9100: %s", path)
		default:
			t.Errorf("unexpected GET %s", path)
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	t.Cleanup(srv.Close)

	p := &Proxmox{BaseURL: srv.URL, TokenID: "operator@pve!inventory", Token: "uuid", Node: "pve-fixture"}
	if err := p.dial(); err != nil {
		t.Fatalf("dial: %v", err)
	}
	return p
}

func TestProxmoxReadGuests(t *testing.T) {
	got, err := newProxmoxGuestStub(t).ReadGuests()
	if err != nil {
		t.Fatalf("ReadGuests: %v", err)
	}
	if len(got) != 3 {
		t.Fatalf("read %d guests, want 3 (the template must not appear): %+v", len(got), got)
	}
	byID := map[string]GuestReading{}
	for _, g := range got {
		byID[g.ID] = g
	}

	live := byID["9107"]
	want := GuestReading{Provider: "proxmox", ID: "9107", Name: "dev-example-blue", Hostname: "dev-example-blue", TailnetAddr: "100.127.255.1"}
	if live != want {
		t.Errorf("running guest read as %+v, want %+v", live, want)
	}

	// A guest with no agent to ask keeps its hypervisor-side identity and
	// nothing more; the empty fields are what makes the checks skip it.
	for _, id := range []string{"9108", "9100"} {
		g := byID[id]
		if g.Name == "" {
			t.Errorf("guest %s lost its name", id)
		}
		if g.Hostname != "" || g.TailnetAddr != "" {
			t.Errorf("guest %s reported %+v; an unreachable agent must leave these empty", id, g)
		}
	}
}

// TestProxmoxReadGuestsAgentSilent covers the ordinary case of a running guest
// whose agent is absent or still booting: every command 500s, and the sweep
// must still succeed with the fields it could not read left empty.
func TestProxmoxReadGuestsAgentSilent(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if strings.HasSuffix(r.URL.Path, "/cluster/resources") {
			io.WriteString(w, `{"data":[{"vmid":9107,"name":"dev-example-blue","type":"qemu","node":"pve-fixture","status":"running","template":0}]}`)
			return
		}
		w.WriteHeader(http.StatusInternalServerError)
		io.WriteString(w, `{"data":null,"errors":{"": "QEMU guest agent is not running"}}`)
	}))
	t.Cleanup(srv.Close)

	p := &Proxmox{BaseURL: srv.URL, TokenID: "operator@pve!inventory", Token: "uuid", Node: "pve-fixture"}
	if err := p.dial(); err != nil {
		t.Fatalf("dial: %v", err)
	}
	got, err := p.ReadGuests()
	if err != nil {
		t.Fatalf("a silent agent must not fail the sweep: %v", err)
	}
	if len(got) != 1 || got[0].Hostname != "" || got[0].TailnetAddr != "" {
		t.Fatalf("read %+v, want one guest with no identity fields", got)
	}
}

// TestGatherGuestsSkipsProvidersThatCannotRead is the no-Proxmox fleet: nothing
// else implements GuestReader, so nothing is read and no error is raised.
func TestGatherGuestsSkipsProvidersThatCannotRead(t *testing.T) {
	readings, errs := GatherGuests([]Provider{&Hetzner{Token: "t"}, &Vultr{Token: "t"}, AWS{Profile: "p", Region: "r"}})
	if len(readings) != 0 || len(errs) != 0 {
		t.Fatalf("GatherGuests on a fleet with no hypervisor returned %+v / %v, want nothing", readings, errs)
	}
}
