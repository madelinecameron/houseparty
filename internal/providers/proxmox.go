package providers

import (
	"bytes"
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/shellquote"
)

// DefaultKeychainService names the macOS keychain item holding the Proxmox API
// token, matching the one pve-mcp writes so a machine set up for one is set up
// for both.
const DefaultKeychainService = "houseparty-proxmox"

// Proxmox reads and provisions guests on one Proxmox VE node — the local
// hypervisor, as opposed to the rented boxes every other provider here covers.
//
// # Why the bootstrap arrives over SSH rather than as cloud-init
//
// Hetzner and Vultr take the bootstrap as user-data on the create call, and the
// box runs it at first boot. Proxmox cannot: arbitrary cloud-init user-data
// lives in a snippet file on the hypervisor's own filesystem (`cicustom`), and
// the API has no endpoint that writes one — upload accepts iso, vztmpl and
// import, and nothing else. Writing the snippet means shell access to the
// hypervisor.
//
// That is a limitation, but taking the SSH path is also the better of the two
// designs here, because the bootstrap carries the Tailscale auth key. A snippet
// is a plaintext file that stays in /var/lib/vz/snippets after the box is built,
// readable by anything with host access, for as long as nobody remembers to
// delete it. Delivering the same script over SSH puts the key on the one machine
// that needs it, through an encrypted channel, and leaves no copy behind on the
// hypervisor.
//
// So Provision clones a template, gives cloud-init only the things it is good at
// (a user, an SSH key, a DHCP lease), boots the guest, waits for the QEMU guest
// agent to report an address, and runs the bootstrap over SSH.
type Proxmox struct {
	BaseURL     string // https://host:8006, no trailing slash
	TokenID     string // user@realm!tokenname
	Token       string // the token's UUID
	Node        string // node name as /nodes reports it
	Fingerprint string // server cert SHA-256; empty verifies against system roots

	http *http.Client
}

func (p *Proxmox) Name() string { return "proxmox" }

// proxmoxDetected builds a Proxmox provider from the environment, using the
// same variable names as the pve-mcp server so a machine that already drives
// Proxmox from an agent needs no second setup. It is skipped, not failed, when
// the node is not configured — the same contract every other provider follows.
func proxmoxDetected() (Provider, string) {
	base, tokenID, node := os.Getenv("PVE_URL"), os.Getenv("PVE_TOKEN_ID"), os.Getenv("PVE_NODE")
	if base == "" || tokenID == "" || node == "" {
		return nil, "proxmox (set PVE_URL, PVE_TOKEN_ID, PVE_NODE)"
	}
	tok := os.Getenv("PVE_TOKEN_SECRET")
	if tok == "" {
		tok = keychainToken()
	}
	if tok == "" {
		return nil, "proxmox (no API token: set PVE_TOKEN_SECRET, or store one in the keychain)"
	}
	p := &Proxmox{
		BaseURL:     strings.TrimRight(base, "/"),
		TokenID:     tokenID,
		Token:       tok,
		Node:        node,
		Fingerprint: os.Getenv("PVE_FINGERPRINT"),
	}
	if err := p.dial(); err != nil {
		return nil, "proxmox (could not connect)"
	}
	return p, ""
}

// keychainToken reads the API token from the macOS keychain, which is where
// pve-mcp keeps it so that it never appears in a command line or a shell
// history. Any failure means "nothing stored here", never a fatal error: the
// environment variable remains a perfectly good way to supply one.
func keychainToken() string {
	if runtime.GOOS != "darwin" {
		return ""
	}
	service := os.Getenv("PVE_KEYCHAIN_SERVICE")
	if service == "" {
		service = DefaultKeychainService
	}
	out, err := exec.Command("security", "find-generic-password", "-s", service, "-w").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}

// dial builds the HTTP client, pinning the node's certificate when a
// fingerprint is configured.
func (p *Proxmox) dial() error {
	tr := http.DefaultTransport.(*http.Transport).Clone()
	if p.Fingerprint != "" {
		want := strings.ToLower(strings.NewReplacer(":", "", " ", "").Replace(p.Fingerprint))
		if len(want) != sha256.Size*2 {
			return fmt.Errorf("PVE_FINGERPRINT is not a SHA-256 digest: expected %d hex characters, got %d",
				sha256.Size*2, len(want))
		}
		if _, err := hex.DecodeString(want); err != nil {
			return fmt.Errorf("PVE_FINGERPRINT is not hex: %w", err)
		}
		// Proxmox ships a self-signed certificate, so the standard verifier can
		// only ever reject it. Skipping the chain and pinning the leaf still
		// authenticates the server, which InsecureSkipVerify alone does not.
		tr.TLSClientConfig = &tls.Config{
			InsecureSkipVerify: true,
			VerifyPeerCertificate: func(rawCerts [][]byte, _ [][]*x509.Certificate) error {
				for _, raw := range rawCerts {
					sum := sha256.Sum256(raw)
					if hex.EncodeToString(sum[:]) == want {
						return nil
					}
				}
				return fmt.Errorf("proxmox certificate does not match PVE_FINGERPRINT; " +
					"if the node's certificate was reissued, re-read ssl_fingerprint from /nodes")
			},
		}
	}
	p.http = &http.Client{Transport: tr, Timeout: 30 * time.Second}
	return nil
}

func (p *Proxmox) client() *http.Client {
	if p.http == nil {
		_ = p.dial()
	}
	return p.http
}

// call issues one API request and returns the unwrapped `data` field.
func (p *Proxmox) call(method, path string, form url.Values) (json.RawMessage, error) {
	var body io.Reader
	if form != nil {
		body = strings.NewReader(form.Encode())
	}
	req, err := http.NewRequest(method, p.BaseURL+"/api2/json"+path, body)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "PVEAPIToken="+p.TokenID+"="+p.Token)
	if form != nil {
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	}

	resp, err := p.client().Do(req)
	if err != nil {
		return nil, fmt.Errorf("proxmox %s %s: %w", method, path, err)
	}
	defer resp.Body.Close()

	raw, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	if !ok2xx(resp.StatusCode) {
		msg := fmt.Sprintf("proxmox %s %s: %d", method, path, resp.StatusCode)
		if t := strings.TrimSpace(string(raw)); t != "" {
			msg += ": " + t
		}
		switch resp.StatusCode {
		case http.StatusUnauthorized:
			msg += " (the token id or its value is wrong, or the token was deleted)"
		case http.StatusForbidden:
			msg += " (the token lacks a privilege on this path; the message above names which)"
		}
		return nil, fmt.Errorf("%s", msg)
	}

	var env struct {
		Data json.RawMessage `json:"data"`
	}
	if err := json.Unmarshal(raw, &env); err != nil {
		return nil, fmt.Errorf("proxmox %s %s: decoding response: %w", method, path, err)
	}
	return env.Data, nil
}

func (p *Proxmox) getInto(path string, v any) error {
	raw, err := p.call(http.MethodGet, path, nil)
	if err != nil {
		return err
	}
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return json.Unmarshal(raw, v)
}

// pveGuest is one VM or container as /cluster/resources reports it.
type pveGuest struct {
	VMID     int     `json:"vmid"`
	Name     string  `json:"name"`
	Type     string  `json:"type"`
	Node     string  `json:"node"`
	Status   string  `json:"status"`
	Template int     `json:"template"`
	MaxCPU   float64 `json:"maxcpu"`
	MaxMem   int64   `json:"maxmem"`
}

func (p *Proxmox) guests() ([]pveGuest, error) {
	var out []pveGuest
	if err := p.getInto("/cluster/resources?type=vm", &out); err != nil {
		return nil, err
	}
	sort.Slice(out, func(i, j int) bool { return out[i].VMID < out[j].VMID })
	return out, nil
}

// List reports every guest on the node as a Resource, so drift detection and
// orphan hunting cover the local hypervisor the same way they cover rented
// boxes.
//
// Templates are excluded: a template is an image, not a running thing, and
// reporting one as a live resource would make every sweep show a service nobody
// deployed.
func (p *Proxmox) List() ([]Resource, error) {
	guests, err := p.guests()
	if err != nil {
		return nil, err
	}
	out := make([]Resource, 0, len(guests))
	for _, g := range guests {
		if g.Template == 1 {
			continue
		}
		out = append(out, Resource{
			Provider: "proxmox",
			ID:       strconv.Itoa(g.VMID),
			Name:     g.Name,
			Kind:     "server",
			Status:   g.Status,
			Region:   g.Node,
			// One slug for every guest, priced at zero in the book: the marginal
			// cost of another VM on a machine you already own is nothing, and
			// leaving it unpriced would report the home fleet as an unknown
			// spend forever.
			Size: "self-hosted",
		})
	}
	return out, nil
}

// findTemplate resolves a template by numeric vmid or by name, and refuses
// anything that is not actually a template — Proxmox only makes linked clones
// from templates, and a full clone of a running VM copies a live disk.
func (p *Proxmox) findTemplate(ref string) (pveGuest, error) {
	guests, err := p.guests()
	if err != nil {
		return pveGuest{}, err
	}
	var templates []string
	var match *pveGuest
	for i, g := range guests {
		if g.Template != 1 {
			continue
		}
		templates = append(templates, fmt.Sprintf("%d (%s)", g.VMID, g.Name))
		if strconv.Itoa(g.VMID) == ref || strings.EqualFold(g.Name, ref) {
			match = &guests[i]
		}
	}
	if match != nil {
		return *match, nil
	}
	if len(templates) == 0 {
		return pveGuest{}, fmt.Errorf("node %q has no templates to clone; create one first", p.Node)
	}
	if ref == "" {
		return pveGuest{}, fmt.Errorf("proxmox needs a template to clone: pass --template, or set HOUSEPARTY_PVE_TEMPLATE.\n"+
			"templates on %s: %s", p.Node, strings.Join(templates, ", "))
	}
	return pveGuest{}, fmt.Errorf("no template %q on %s; available: %s", ref, p.Node, strings.Join(templates, ", "))
}

func (p *Proxmox) nextVMID() (int, error) {
	raw, err := p.call(http.MethodGet, "/cluster/nextid", nil)
	if err != nil {
		return 0, err
	}
	// Proxmox has returned this as a bare number and as a quoted string across
	// versions, so accept either rather than depending on which one this node is.
	n, err := strconv.Atoi(strings.Trim(strings.TrimSpace(string(raw)), `"`))
	if err != nil {
		return 0, fmt.Errorf("cluster/nextid returned %s, which is not an id: %w", raw, err)
	}
	return n, nil
}

// waitTask polls a Proxmox task until it stops. Almost every mutating call is
// asynchronous: the HTTP response only says the task was accepted, so returning
// there would report success for a clone that later fails on a full disk.
func (p *Proxmox) waitTask(upid string, timeout time.Duration) error {
	if timeout <= 0 {
		timeout = 15 * time.Minute
	}
	deadline := time.Now().Add(timeout)
	base := "/nodes/" + url.PathEscape(taskNode(upid, p.Node)) + "/tasks/" + url.PathEscape(upid)
	for {
		var status struct {
			Status     string `json:"status"`
			ExitStatus string `json:"exitstatus"`
		}
		if err := p.getInto(base+"/status", &status); err != nil {
			return err
		}
		if status.Status == "stopped" {
			if status.ExitStatus != "OK" {
				return fmt.Errorf("proxmox task failed: %s%s", status.ExitStatus, p.taskLog(base))
			}
			return nil
		}
		if time.Now().After(deadline) {
			return fmt.Errorf("proxmox task %s still running after %s; it may yet succeed", upid, timeout)
		}
		time.Sleep(time.Second)
	}
}

// mutate issues a write and waits for the task it returns, tolerating the
// endpoints that answer synchronously with a null instead of a UPID.
func (p *Proxmox) mutate(method, path string, form url.Values, timeout time.Duration) error {
	raw, err := p.call(method, path, form)
	if err != nil {
		return err
	}
	var upid string
	if err := json.Unmarshal(raw, &upid); err != nil || upid == "" {
		return nil // completed synchronously; there is no task to wait on
	}
	return p.waitTask(upid, timeout)
}

// taskNode reads the node out of a UPID, which is shaped
// UPID:<node>:<pid>:<pstart>:<starttime>:<type>:<id>:<user>:. Tasks are polled
// on the node that ran them, and that is not always the configured one — a
// clone runs on whichever node holds the template. Anything unparseable falls
// back to the configured node rather than failing: the poll is diagnostics, and
// losing it should not fail a provision that otherwise worked.
func taskNode(upid, fallback string) string {
	parts := strings.Split(upid, ":")
	if len(parts) > 1 && parts[0] == "UPID" && parts[1] != "" {
		return parts[1]
	}
	return fallback
}

func (p *Proxmox) taskLog(base string) string {
	var lines []struct {
		Text string `json:"t"`
	}
	if err := p.getInto(base+"/log?limit=20", &lines); err != nil {
		return ""
	}
	var kept []string
	for _, l := range lines {
		if strings.TrimSpace(l.Text) != "" {
			kept = append(kept, l.Text)
		}
	}
	if len(kept) == 0 {
		return ""
	}
	return "\n" + strings.Join(kept, "\n")
}

// ProxmoxSize is cores and memory for a guest, parsed from a "2c-4g" slug.
// Proxmox has no plan catalogue — a VM is whatever you give it — so the size
// slug is the specification rather than a name to look up.
type ProxmoxSize struct {
	Cores    int
	MemoryMB int
	DiskGB   int // 0 leaves the template's disk alone
}

// ParseProxmoxSize reads "2c-4g" (two cores, four gigabytes) and the optional
// third field in "2c-4g-40", which grows the cloned disk to 40 GB. A disk can
// only grow: Proxmox cannot shrink one.
func ParseProxmoxSize(slug string) (ProxmoxSize, error) {
	parts := strings.Split(strings.ToLower(strings.TrimSpace(slug)), "-")
	if len(parts) < 2 || len(parts) > 3 {
		return ProxmoxSize{}, fmt.Errorf("proxmox size %q is not <cores>c-<memory>g[-<disk>]: for example 2c-4g or 2c-4g-40", slug)
	}
	cores, err := strconv.Atoi(strings.TrimSuffix(parts[0], "c"))
	if err != nil || cores < 1 {
		return ProxmoxSize{}, fmt.Errorf("proxmox size %q: %q is not a core count like 2c", slug, parts[0])
	}
	gb, err := strconv.Atoi(strings.TrimSuffix(parts[1], "g"))
	if err != nil || gb < 1 {
		return ProxmoxSize{}, fmt.Errorf("proxmox size %q: %q is not a memory size like 4g", slug, parts[1])
	}
	size := ProxmoxSize{Cores: cores, MemoryMB: gb * 1024}
	if len(parts) == 3 {
		disk, err := strconv.Atoi(parts[2])
		if err != nil || disk < 1 {
			return ProxmoxSize{}, fmt.Errorf("proxmox size %q: %q is not a disk size in GB like 40", slug, parts[2])
		}
		size.DiskGB = disk
	}
	return size, nil
}

// ProxmoxProvisionOpts are the settings that have no equivalent on a cloud
// provider, so they do not belong in the shared ProvisionOpts.
type ProxmoxProvisionOpts struct {
	Template string // template name or vmid to clone
	SSHUser  string // the cloud-init user the bootstrap runs as
	Full     bool   // full clone (independent) rather than linked (instant, tied to the template)
	Storage  string // target storage for a full clone
	// SkipBootstrap creates and boots the box but does not run the bootstrap,
	// for an operator who would rather run it themselves.
	SkipBootstrap bool
	BootstrapPath string // local script for the manual setup command
	// Progress receives one line per step. Provisioning a local VM takes minutes
	// and involves a clone, a boot, an agent handshake and an SSH run; silence
	// for that long reads as a hang.
	Progress func(string)
	// Setup, when set, runs on the guest as SSHUser after cloud-init and before
	// the bootstrap. It is skipped with SkipBootstrap.
	Setup *GuestSetup
}

// GuestSetup is a script run on a new guest with its input piped in on stdin.
// It is how per-box credentials reach a box: the script is fixed text that
// carries no secret, and the secrets travel only in the SSH session's stdin,
// so they are never in a command line or a file on either end.
//
// Input is called once the guest answers on SSH, so a credential it mints is
// not spent on a clone that never came up.
type GuestSetup struct {
	Describe string // one progress line
	Script   string
	Input    func() (string, error)
}

// Provision clones a template into a new guest, boots it, and runs the bootstrap
// on it over SSH. See the type comment for why the bootstrap does not arrive as
// cloud-init user-data the way it does on Hetzner and Vultr.
func (p *Proxmox) Provision(o ProvisionOpts) (*Provisioned, error) {
	return p.ProvisionOn(o, ProxmoxProvisionOpts{})
}

// ProvisionOn is Provision with the Proxmox-specific settings the shared
// ProvisionOpts cannot carry.
func (p *Proxmox) ProvisionOn(o ProvisionOpts, px ProxmoxProvisionOpts) (*Provisioned, error) {
	say := px.Progress
	if say == nil {
		say = func(string) {}
	}

	d, _ := ProvisionDefaults("proxmox")
	o.applyDefaults(d)
	size, err := ParseProxmoxSize(o.ServerType)
	if err != nil {
		return nil, err
	}
	if px.Template == "" {
		px.Template = os.Getenv("HOUSEPARTY_PVE_TEMPLATE")
	}
	tmpl, err := p.findTemplate(px.Template)
	if err != nil {
		return nil, err
	}
	sshUser := px.SSHUser
	if sshUser == "" {
		sshUser = "root"
	}

	pubKeys, err := readPublicKeys(o.SSHKeyIDs)
	if err != nil {
		return nil, err
	}
	if len(pubKeys) == 0 && !px.SkipBootstrap {
		return nil, fmt.Errorf("proxmox needs an SSH public key to inject, because the bootstrap is delivered over SSH: " +
			"pass --ssh-key <path to a .pub>, or --no-bootstrap to run it yourself")
	}

	newID, err := p.nextVMID()
	if err != nil {
		return nil, err
	}

	say(fmt.Sprintf("cloning template %d (%s) → vmid %d", tmpl.VMID, tmpl.Name, newID))
	clone := url.Values{}
	clone.Set("newid", strconv.Itoa(newID))
	clone.Set("name", o.Name)
	if px.Full {
		clone.Set("full", "1")
		if px.Storage != "" {
			// Proxmox rejects a target storage on a linked clone, since the disk
			// is not copied anywhere, so this only goes on the full path.
			clone.Set("storage", px.Storage)
		}
	} else {
		clone.Set("full", "0")
	}
	tmplPath := fmt.Sprintf("/nodes/%s/qemu/%d", url.PathEscape(tmpl.Node), tmpl.VMID)
	if err := p.mutate(http.MethodPost, tmplPath+"/clone", clone, 20*time.Minute); err != nil {
		return nil, fmt.Errorf("cloning template %d: %w", tmpl.VMID, err)
	}

	// A clone with no explicit target stays on the source node, which is not
	// necessarily the one configured in PVE_NODE. Addressing the new guest
	// through the configured node instead would 404 on every call after the
	// clone the moment the template lived somewhere else.
	guestNode := tmpl.Node
	guestPath := fmt.Sprintf("/nodes/%s/qemu/%d", url.PathEscape(guestNode), newID)
	provisioned := &Provisioned{Provider: "proxmox", ID: strconv.Itoa(newID)}

	// From here on a failure leaves a half-built guest behind. Say where it is
	// rather than deleting it: destroying a VM to tidy up an error is how a tool
	// removes something that was not only its own.
	fail := func(err error) (*Provisioned, error) {
		return provisioned, fmt.Errorf("%w\n(vmid %d was created and is left in place; "+
			"inspect it with `qm config %d`)", err, newID, newID)
	}

	say("configuring cores, memory, cloud-init user and key")
	cfg := url.Values{}
	cfg.Set("cores", strconv.Itoa(size.Cores))
	cfg.Set("memory", strconv.Itoa(size.MemoryMB))
	cfg.Set("ciuser", sshUser)
	cfg.Set("ipconfig0", "ip=dhcp")
	cfg.Set("agent", "enabled=1")
	if len(pubKeys) > 0 {
		cfg.Set("sshkeys", encodeSSHKeys(pubKeys))
	}
	// The template may carry a cicustom vendor snippet that provisions it as
	// something else entirely — a developer workstation, in this fleet. Dropping
	// it is what makes the clone a plain base for the houseparty bootstrap
	// rather than a second dev box wearing a service's name.
	cfg.Set("delete", "cicustom")
	if err := p.mutate(http.MethodPut, guestPath+"/config", cfg, 5*time.Minute); err != nil {
		return fail(fmt.Errorf("configuring vmid %d: %w", newID, err))
	}

	say("closing the guest firewall (management, ICMP and Tailscale only)")
	if err := p.closeGuestFirewall(guestPath); err != nil {
		return fail(fmt.Errorf("guest firewall for vmid %d: %w", newID, err))
	}

	if size.DiskGB > 0 {
		say(fmt.Sprintf("growing disk to %dG", size.DiskGB))
		resize := url.Values{}
		resize.Set("disk", "scsi0")
		resize.Set("size", strconv.Itoa(size.DiskGB)+"G")
		if _, err := p.call(http.MethodPut, guestPath+"/resize", resize); err != nil {
			// A disk already at least this big is not a failed provision;
			// Proxmox simply refuses to shrink one.
			say(fmt.Sprintf("disk not resized: %v", err))
		}
	}

	say("starting the guest")
	if err := p.mutate(http.MethodPost, guestPath+"/status/start", url.Values{}, 5*time.Minute); err != nil {
		return fail(fmt.Errorf("starting vmid %d: %w", newID, err))
	}

	say("waiting for the guest agent to report an address")
	ip, err := p.waitForAddress(guestNode, newID, 5*time.Minute)
	if err != nil {
		return fail(err)
	}
	provisioned.IPv4 = ip
	say("guest is up at " + ip)

	if px.SkipBootstrap {
		say("Bootstrap skipped. Set TS_AUTHKEY in your local shell when ready, then run")
		say("  " + manualBootstrapCommand(sshUser, ip, px.BootstrapPath))
		return provisioned, nil
	}

	say("waiting for sshd")
	if err := waitForSSH(sshUser, ip, 3*time.Minute); err != nil {
		return fail(err)
	}

	say("waiting for cloud-init to finish its first boot")
	if err := waitForCloudInit(sshUser, ip, cloudInitTimeout); err != nil {
		return fail(err)
	}

	if px.Setup != nil {
		say(px.Setup.Describe)
		if err := runGuestSetup(sshUser, ip, px.Setup); err != nil {
			return fail(err)
		}
	}

	say("running the bootstrap over SSH (this installs Docker, Tailscale and the stack)")
	err = runBootstrapOverSSH(sshUser, ip, o.UserData, say)
	if isSSHConnectionLost(err) {
		// A firewall change during setup may leave only the tailnet reachable.
		say("lost the SSH session on " + ip + "; running the bootstrap again over the tailnet as " + o.Name)
		if err = waitForSSH(sshUser, o.Name, 3*time.Minute); err == nil {
			err = runBootstrapOverSSH(sshUser, o.Name, o.UserData, say)
		}
	}
	if err != nil {
		return fail(err)
	}
	say("bootstrap finished")
	return provisioned, nil
}

// guestFirewallRules are the inbound rules every new guest gets. Proxmox does
// not copy a template's firewall file on clone, and the cluster's own inbound
// policy is ACCEPT, so without these a clone answers every port to every other
// guest on the flat LAN. The management ipset (the operator's Mac) keeps SSH
// for the bootstrap; Tailscale's direct path and ICMP keep the guest
// reachable. Everything else arrives over tailscale0, which this firewall
// does not see.
var guestFirewallRules = []url.Values{
	{"type": {"in"}, "action": {"ACCEPT"}, "proto": {"udp"}, "dport": {"41641"}, "comment": {"tailscale direct path"}, "enable": {"1"}},
	{"type": {"in"}, "action": {"ACCEPT"}, "source": {"+dc/management"}, "enable": {"1"}},
	{"type": {"in"}, "action": {"ACCEPT"}, "proto": {"icmp"}, "enable": {"1"}},
}

// closeGuestFirewall gives a new guest its own firewall with an inbound DROP
// policy, before it first boots.
func (p *Proxmox) closeGuestFirewall(guestPath string) error {
	for _, rule := range guestFirewallRules {
		if _, err := p.call(http.MethodPost, guestPath+"/firewall/rules", rule); err != nil {
			return fmt.Errorf("adding rule %v: %w", rule, err)
		}
	}
	opts := url.Values{}
	opts.Set("enable", "1")
	opts.Set("policy_in", "DROP")
	opts.Set("policy_out", "ACCEPT")
	opts.Set("dhcp", "1")
	opts.Set("ndp", "1")
	opts.Set("log_level_in", "info")
	if _, err := p.call(http.MethodPut, guestPath+"/firewall/options", opts); err != nil {
		return fmt.Errorf("setting options: %w", err)
	}
	return nil
}

// waitForAddress polls the QEMU guest agent until the VM reports a routable
// IPv4. This is the only way to learn a DHCP guest's address: the config records
// "dhcp" as the intent and nothing about the result.
func (p *Proxmox) waitForAddress(node string, vmid int, timeout time.Duration) (string, error) {
	path := fmt.Sprintf("/nodes/%s/qemu/%d/agent/network-get-interfaces", url.PathEscape(node), vmid)
	deadline := time.Now().Add(timeout)
	var last error
	for time.Now().Before(deadline) {
		var reply struct {
			Result []struct {
				Name        string `json:"name"`
				IPAddresses []struct {
					Type    string `json:"ip-address-type"`
					Address string `json:"ip-address"`
				} `json:"ip-addresses"`
			} `json:"result"`
		}
		if err := p.getInto(path, &reply); err != nil {
			last = err
		} else if ip := firstRoutableIPv4(reply.Result); ip != "" {
			return ip, nil
		}
		time.Sleep(3 * time.Second)
	}
	msg := fmt.Sprintf("vmid %d did not report an IPv4 address within %s", vmid, timeout)
	if last != nil {
		msg += fmt.Sprintf(" (last error: %v)", last)
	}
	return "", fmt.Errorf("%s; the template needs qemu-guest-agent installed and enabled", msg)
}

// firstRoutableIPv4 picks the address to reach the guest on. Loopback is not an
// address anyone else can use, and the tailnet interface is deliberately skipped:
// the bootstrap is what installs Tailscale, so at this point a 100.x address
// belongs to the template's own prior identity rather than to this new box.
func firstRoutableIPv4(ifaces []struct {
	Name        string `json:"name"`
	IPAddresses []struct {
		Type    string `json:"ip-address-type"`
		Address string `json:"ip-address"`
	} `json:"ip-addresses"`
}) string {
	for _, iface := range ifaces {
		if iface.Name == "lo" || strings.HasPrefix(iface.Name, "tailscale") {
			continue
		}
		for _, a := range iface.IPAddresses {
			if a.Type != "ipv4" || a.Address == "" {
				continue
			}
			if strings.HasPrefix(a.Address, "127.") {
				continue
			}
			return a.Address
		}
	}
	return ""
}

// readPublicKeys turns --ssh-key values into key material. A value is either a
// path to a .pub file or the key itself, so an operator can pass either without
// houseparty having to guess which one they meant.
func readPublicKeys(refs []string) ([]string, error) {
	if len(refs) == 0 {
		// Fall back to the usual identities, newest algorithm first, so the
		// common case needs no flag at all.
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, nil
		}
		for _, name := range []string{"id_ed25519.pub", "id_rsa.pub"} {
			if b, err := os.ReadFile(filepath.Join(home, ".ssh", name)); err == nil {
				return []string{strings.TrimSpace(string(b))}, nil
			}
		}
		return nil, nil
	}
	var keys []string
	for _, ref := range refs {
		if strings.HasPrefix(ref, "ssh-") || strings.HasPrefix(ref, "ecdsa-") {
			keys = append(keys, strings.TrimSpace(ref))
			continue
		}
		b, err := os.ReadFile(expandHome(ref))
		if err != nil {
			return nil, fmt.Errorf("reading ssh key %q: %w", ref, err)
		}
		keys = append(keys, strings.TrimSpace(string(b)))
	}
	return keys, nil
}

func expandHome(path string) string {
	if !strings.HasPrefix(path, "~/") {
		return path
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return path
	}
	return filepath.Join(home, path[2:])
}

// sshArgs are the options every SSH call here shares. Host key checking is
// accept-new rather than off: the guest was created seconds ago and has no entry
// yet, but a *changed* key on a later call still fails, which is the part that
// matters.
//
// The keepalive turns a session whose packets are silently dropped into an exit
// within a minute, instead of a hang.
func sshArgs(user, host string, extra ...string) []string {
	args := []string{
		"-o", "BatchMode=yes",
		"-o", "StrictHostKeyChecking=accept-new",
		"-o", "ConnectTimeout=10",
		"-o", "ServerAliveInterval=15",
		"-o", "ServerAliveCountMax=4",
		"-o", "UserKnownHostsFile=" + filepath.Join(os.TempDir(), "houseparty-known-hosts"),
		user + "@" + host,
	}
	return append(args, extra...)
}

// sshCommand is a var so tests can stand in for ssh.
var sshCommand = func(args ...string) *exec.Cmd { return exec.Command("ssh", args...) }

// isSSHConnectionLost reports whether ssh itself failed (exit 255), as opposed
// to the remote command exiting non-zero.
func isSSHConnectionLost(err error) bool {
	var ee *exec.ExitError
	return errors.As(err, &ee) && ee.ExitCode() == 255
}

const cloudInitTimeout = 20 * time.Minute

// cloudInitWait exits 0 when cloud-init is done or absent. `cloud-init status
// --wait` exits 2 for "done with recoverable errors", such as a deprecated key
// in the Proxmox-generated user-data, and that is a finished first boot too.
const cloudInitWait = `command -v cloud-init >/dev/null 2>&1 || exit 0
cloud-init status --wait >/dev/null
rc=$?
[ "$rc" -eq 2 ] && exit 0
exit "$rc"`

// waitForCloudInit blocks until the guest's first boot is finished. With
// ciupgrade on, cloud-init runs apt upgrade on first boot, and a bootstrap that
// starts during it fails on the dpkg lock.
func waitForCloudInit(user, host string, timeout time.Duration) error {
	cmd := sshCommand(sshArgs(user, host, "sh -c "+shellquote.Quote(cloudInitWait))...)
	done := make(chan error, 1)
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("waiting for cloud-init on %s@%s: %w", user, host, err)
	}
	go func() { done <- cmd.Wait() }()
	select {
	case err := <-done:
		if err != nil {
			return fmt.Errorf("cloud-init on %s did not finish cleanly (%v); see `cloud-init status --long` on the box", host, err)
		}
		return nil
	case <-time.After(timeout):
		_ = cmd.Process.Kill()
		<-done
		return fmt.Errorf("cloud-init on %s was still running after %s; see `cloud-init status --long` on the box", host, timeout)
	}
}

func waitForSSH(user, host string, timeout time.Duration) error {
	deadline := time.Now().Add(timeout)
	var last error
	for time.Now().Before(deadline) {
		if err := sshCommand(sshArgs(user, host, "true")...).Run(); err == nil {
			return nil
		} else {
			last = err
		}
		time.Sleep(5 * time.Second)
	}
	return fmt.Errorf("no SSH on %s@%s within %s (last: %v); "+
		"cloud-init may still be applying the key, or the user may be wrong (--ssh-user)", user, host, timeout, last)
}

func manualBootstrapCommand(user, host, path string) string {
	if path == "" {
		path = "path/to/bootstrap.sh"
	}
	// Read the key after sudo has cleared the environment. The rest of
	// the same input stream is the script, evaluated in that shell.
	remote := `bash -c "IFS= read -r TS_AUTHKEY && source /dev/stdin"`
	if user != "root" {
		remote = "sudo -n " + remote
	}
	return fmt.Sprintf(`{ printf '%%s\n' "${TS_AUTHKEY:?set TS_AUTHKEY}" && cat; } < %s | ssh -T -- %s %s`,
		shellquote.Quote(path), shellquote.Quote(user+"@"+host), shellquote.Quote(remote))
}

// runBootstrapOverSSH pipes the bootstrap to the guest and runs it. The script
// goes in on stdin rather than being written to a file first: it carries the
// Tailscale auth key, and a file would leave that key on the guest's disk after
// the run.
func runBootstrapOverSSH(user, host, script string, say func(string)) error {
	shell := "bash -s"
	if user != "root" {
		shell = "sudo -n bash -s"
	}
	cmd := sshCommand(sshArgs(user, host, shell)...)
	cmd.Stdin = strings.NewReader(script)

	var out bytes.Buffer
	cmd.Stdout = &out
	cmd.Stderr = &out
	err := cmd.Run()
	for _, line := range strings.Split(strings.TrimRight(out.String(), "\n"), "\n") {
		if strings.TrimSpace(line) != "" {
			say("  " + line)
		}
	}
	if err != nil {
		return fmt.Errorf("bootstrap failed on %s@%s: %w", user, host, err)
	}
	return nil
}

func runGuestSetup(user, host string, s *GuestSetup) error {
	input, err := s.Input()
	if err != nil {
		return err
	}
	cmd := sshCommand(sshArgs(user, host, "bash -c "+shellquote.Quote(s.Script))...)
	cmd.Stdin = strings.NewReader(input)
	out, err := cmd.CombinedOutput()
	if err != nil {
		return fmt.Errorf("%s failed on %s@%s: %w\n%s", s.Describe, user, host, err, strings.TrimSpace(string(out)))
	}
	return nil
}

// encodeSSHKeys renders authorized-keys content the way Proxmox stores it.
//
// The sshkeys parameter is kept URL-encoded and validated on the way in, so the
// value has to arrive already encoded: the form encoder escapes it a second
// time, Proxmox unescapes once, and what remains is the encoded form it wants.
// A raw key is rejected with "invalid urlencoded string".
//
// Spaces must become %20 rather than '+'. Proxmox unescapes with Perl's
// uri_unescape, which treats '+' as a literal plus, so QueryEscape's default
// would corrupt any key whose base64 blob contains one.
func encodeSSHKeys(keys []string) string {
	return strings.ReplaceAll(url.QueryEscape(strings.Join(keys, "\n")), "+", "%20")
}
