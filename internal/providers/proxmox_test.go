package providers

import (
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// proxmoxStub serves the read endpoints the provider touches and records every
// write, so a test can assert on what would have been sent to a real node.
type proxmoxStub struct {
	*httptest.Server
	writes []recordedWrite
	t      *testing.T
}

type recordedWrite struct {
	Method string
	Path   string
	Form   url.Values
}

const stubResources = `{"data":[
	{"vmid":9100,"name":"example-subnet-router","type":"lxc","node":"pve-fixture","status":"running","template":0},
	{"vmid":9108,"name":"example-workstation","type":"qemu","node":"pve-fixture","status":"running","template":0},
	{"vmid":9112,"name":"vm-template-v2","type":"qemu","node":"pve-fixture","status":"stopped","template":1},
	{"vmid":9109,"name":"vm-template-v1","type":"qemu","node":"pve-fixture","status":"stopped","template":1}]}`

func newProxmoxStub(t *testing.T) (*Proxmox, *proxmoxStub) {
	t.Helper()
	stub := &proxmoxStub{t: t}
	stub.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		path := strings.TrimPrefix(r.URL.Path, "/api2/json")

		if r.Method != http.MethodGet {
			_ = r.ParseForm()
			stub.writes = append(stub.writes, recordedWrite{Method: r.Method, Path: path, Form: r.PostForm})
			// Answer synchronously with a null rather than a UPID: there is no
			// task machinery in the stub, and the provider must cope with both.
			io.WriteString(w, `{"data":null}`)
			return
		}

		switch {
		case path == "/cluster/resources":
			io.WriteString(w, stubResources)
		case path == "/cluster/nextid":
			io.WriteString(w, `{"data":"9122"}`)
		case strings.HasSuffix(path, "/agent/network-get-interfaces"):
			io.WriteString(w, `{"data":{"result":[
				{"name":"lo","ip-addresses":[{"ip-address-type":"ipv4","ip-address":"127.0.0.1"}]},
				{"name":"eth0","ip-addresses":[{"ip-address-type":"ipv4","ip-address":"192.0.2.21"}]}]}}`)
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
	return p, stub
}

func TestProxmoxListExcludesTemplates(t *testing.T) {
	p, _ := newProxmoxStub(t)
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

func TestProxmoxFindTemplateNamesWhatExists(t *testing.T) {
	p, _ := newProxmoxStub(t)

	if _, err := p.findTemplate("vm-template-v2"); err != nil {
		t.Errorf("by name: %v", err)
	}
	if _, err := p.findTemplate("9112"); err != nil {
		t.Errorf("by vmid: %v", err)
	}

	// A guest that exists but is not a template must not be cloned as one.
	err := mustErr(t, func() error { _, e := p.findTemplate("example-workstation"); return e })
	if !strings.Contains(err.Error(), "vm-template-v2") {
		t.Errorf("error should list the real templates so the operator can pick one, got: %v", err)
	}

	// With nothing named at all, the error has to teach the flag.
	err = mustErr(t, func() error { _, e := p.findTemplate(""); return e })
	if !strings.Contains(err.Error(), "--template") {
		t.Errorf("error should name --template, got: %v", err)
	}
}

func TestManualBootstrapCommand(t *testing.T) {
	if _, err := exec.LookPath("bash"); err != nil {
		t.Skip("requires bash")
	}
	path := filepath.Join(t.TempDir(), "test's bootstrap.sh")
	if err := os.WriteFile(path, []byte("test \"$TS_AUTHKEY\" = fixture-key && echo ready\n"), 0o700); err != nil {
		t.Fatal(err)
	}
	for _, user := range []string{"root", "deploy"} {
		line := manualBootstrapCommand(user, "192.0.2.1", path)
		if strings.Contains(line, "fixture-key") || strings.Contains(line, "sudo -n") != (user != "root") {
			t.Fatal("unexpected key or privilege handling in manual setup")
		}
		cmd := exec.Command("bash", "-c", `
ssh() {
    [[ "$1" == -T && "$2" == -- && "$4" != *fixture-key* ]] || return 1
    unset TS_AUTHKEY
    bash -c "${4#sudo -n }"
}
TS_AUTHKEY=fixture-key
`+line)
		if out, err := cmd.CombinedOutput(); err != nil || string(out) != "ready\n" {
			t.Fatalf("manual setup as %s failed: %v, %s", user, err, out)
		}
	}
}

func TestProxmoxProvisionClonesConfiguresAndBoots(t *testing.T) {
	p, stub := newProxmoxStub(t)
	var progress []string

	res, err := p.ProvisionOn(ProvisionOpts{
		Name:       "acme-prod-web",
		ServerType: "2c-4g",
		UserData:   "#!/usr/bin/env bash\necho bootstrap\n",
		SSHKeyIDs:  []string{"ssh-ed25519 AAAAC3Nz test@example"},
	}, ProxmoxProvisionOpts{
		Template: "vm-template-v2", SkipBootstrap: true,
		Progress: func(s string) { progress = append(progress, s) },
	})
	if err != nil {
		t.Fatalf("ProvisionOn: %v", err)
	}
	if !strings.Contains(strings.Join(progress, "\n"), "read -r TS_AUTHKEY") {
		t.Fatal("manual bootstrap instructions must supply TS_AUTHKEY over stdin")
	}
	if res.ID != "9122" {
		t.Errorf("new vmid = %q, want 9122 (from /cluster/nextid)", res.ID)
	}
	if res.IPv4 != "192.0.2.21" {
		t.Errorf("IPv4 = %q, want the eth0 address, not loopback", res.IPv4)
	}

	clone := stub.write(t, "/nodes/pve-fixture/qemu/9112/clone")
	if clone.Form.Get("newid") != "9122" || clone.Form.Get("name") != "acme-prod-web" {
		t.Errorf("clone form = %v", clone.Form)
	}
	if clone.Form.Get("full") != "0" {
		t.Errorf("clone should be linked by default, got full=%q", clone.Form.Get("full"))
	}

	cfg := stub.write(t, "/nodes/pve-fixture/qemu/9122/config")
	if cfg.Form.Get("cores") != "2" || cfg.Form.Get("memory") != "4096" {
		t.Errorf("2c-4g should be 2 cores and 4096 MB, got cores=%q memory=%q",
			cfg.Form.Get("cores"), cfg.Form.Get("memory"))
	}
	// The template provisions a developer workstation through a cicustom vendor
	// snippet. Leaving it attached would make the service box a second dev box.
	if cfg.Form.Get("delete") != "cicustom" {
		t.Errorf("config must delete cicustom, got delete=%q", cfg.Form.Get("delete"))
	}
	// Proxmox keeps sshkeys URL-encoded and validates that on the way in, so a
	// raw key is rejected with "invalid urlencoded string" — a failure only a
	// real node produces.
	if got := cfg.Form.Get("sshkeys"); got != "ssh-ed25519%20AAAAC3Nz%20test%40example" {
		t.Errorf("sshkeys = %q, want it URL-encoded with %%20 for spaces", got)
	}

	// The clone gets its own inbound DROP firewall before it boots, with the
	// rules opened before the policy closes.
	opts := stub.write(t, "/nodes/pve-fixture/qemu/9122/firewall/options")
	if opts.Method != http.MethodPut || opts.Form.Get("enable") != "1" || opts.Form.Get("policy_in") != "DROP" {
		t.Errorf("firewall options = %s %v, want PUT enable=1 policy_in=DROP", opts.Method, opts.Form)
	}
	var rules []url.Values
	optsAt, startAt := -1, -1
	for i, w := range stub.writes {
		switch w.Path {
		case "/nodes/pve-fixture/qemu/9122/firewall/rules":
			if optsAt >= 0 {
				t.Error("a rule was added after the DROP policy was set")
			}
			rules = append(rules, w.Form)
		case "/nodes/pve-fixture/qemu/9122/firewall/options":
			optsAt = i
		case "/nodes/pve-fixture/qemu/9122/status/start":
			startAt = i
		}
	}
	if len(rules) != 3 {
		t.Fatalf("got %d firewall rules, want 3: %v", len(rules), rules)
	}
	if rules[0].Get("dport") != "41641" || rules[1].Get("source") != "+dc/management" || rules[2].Get("proto") != "icmp" {
		t.Errorf("firewall rules = %v", rules)
	}
	if startAt < optsAt {
		t.Error("the guest was started before its firewall was closed")
	}
}

func TestProxmoxProvisionRefusesWithoutAKey(t *testing.T) {
	p, _ := newProxmoxStub(t)
	t.Setenv("HOME", t.TempDir()) // no ~/.ssh identity to fall back on

	_, err := p.ProvisionOn(ProvisionOpts{Name: "x", ServerType: "2c-4g"},
		ProxmoxProvisionOpts{Template: "9112"})
	if err == nil {
		t.Fatal("provisioning without an SSH key should fail: the bootstrap is delivered over SSH")
	}
	if !strings.Contains(err.Error(), "--ssh-key") {
		t.Errorf("error should name --ssh-key, got: %v", err)
	}
}

func TestParseProxmoxSize(t *testing.T) {
	for _, tc := range []struct {
		in   string
		want ProxmoxSize
		bad  bool
	}{
		{in: "2c-4g", want: ProxmoxSize{Cores: 2, MemoryMB: 4096}},
		{in: "8c-32g", want: ProxmoxSize{Cores: 8, MemoryMB: 32768}},
		{in: "2c-4g-40", want: ProxmoxSize{Cores: 2, MemoryMB: 4096, DiskGB: 40}},
		{in: "2-4", want: ProxmoxSize{Cores: 2, MemoryMB: 4096}}, // suffixes are optional
		{in: "cx22", bad: true}, // a Hetzner slug is not a size here
		{in: "2c", bad: true},
		{in: "0c-4g", bad: true},
		{in: "2c-4g-0", bad: true},
		{in: "2c-4g-40-x", bad: true},
	} {
		got, err := ParseProxmoxSize(tc.in)
		if tc.bad {
			if err == nil {
				t.Errorf("ParseProxmoxSize(%q) = %+v, want an error", tc.in, got)
			}
			continue
		}
		if err != nil {
			t.Errorf("ParseProxmoxSize(%q): %v", tc.in, err)
			continue
		}
		if got != tc.want {
			t.Errorf("ParseProxmoxSize(%q) = %+v, want %+v", tc.in, got, tc.want)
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

func TestProxmoxNextVMIDAcceptsBothShapes(t *testing.T) {
	// Proxmox has returned this as a bare number and as a quoted string across
	// versions; depending on one would break on the other.
	for body, want := range map[string]int{`{"data":"9122"}`: 9122, `{"data":9123}`: 9123} {
		srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			io.WriteString(w, body)
		}))
		p := &Proxmox{BaseURL: srv.URL, TokenID: "a!b", Token: "c", Node: "n"}
		_ = p.dial()
		got, err := p.nextVMID()
		if err != nil || got != want {
			t.Errorf("nextVMID from %s = %d, %v; want %d", body, got, err, want)
		}
		srv.Close()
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

// write returns the recorded write for a path, failing the test when the
// provider never made it.
func (s *proxmoxStub) write(t *testing.T, path string) recordedWrite {
	t.Helper()
	for _, w := range s.writes {
		if w.Path == path {
			return w
		}
	}
	var seen []string
	for _, w := range s.writes {
		seen = append(seen, w.Method+" "+w.Path)
	}
	t.Fatalf("no write to %s; recorded: %s", path, strings.Join(seen, ", "))
	return recordedWrite{}
}

func mustErr(t *testing.T, fn func() error) error {
	t.Helper()
	err := fn()
	if err == nil {
		t.Fatal("expected an error")
	}
	return err
}

func TestTaskNodeComesFromTheUPID(t *testing.T) {
	// A clone runs on whichever node holds the template, so polling the
	// configured node would 404 on a multi-node cluster.
	upid := "UPID:pve2:0000ABCD:0012:68B1:qmclone:9112:root@pam:"
	if got := taskNode(upid, "proxmox"); got != "pve2" {
		t.Errorf("taskNode(%q) = %q, want pve2", upid, got)
	}
	for _, junk := range []string{"", "not-a-upid", "UPID:"} {
		if got := taskNode(junk, "proxmox"); got != "proxmox" {
			t.Errorf("taskNode(%q) = %q, want the fallback", junk, got)
		}
	}
}

func TestEncodeSSHKeys(t *testing.T) {
	// '+' must survive as %2B: Proxmox unescapes with Perl's uri_unescape, which
	// reads a literal '+' rather than a space, so QueryEscape's default encoding
	// of space as '+' would corrupt any base64 blob containing one.
	got := encodeSSHKeys([]string{"ssh-rsa AAAB3+xy/z user@host"})
	if strings.Contains(got, "+") {
		t.Errorf("encodeSSHKeys left a bare '+' in %q", got)
	}
	if !strings.Contains(got, "%20") {
		t.Errorf("spaces must encode as %%20, got %q", got)
	}
	if !strings.Contains(got, "%2B") {
		t.Errorf("a literal plus must encode as %%2B, got %q", got)
	}

	// Several keys are one newline-separated value.
	if got := encodeSSHKeys([]string{"a b", "c d"}); got != "a%20b%0Ac%20d" {
		t.Errorf("two keys = %q, want them newline-joined", got)
	}
}
