package providers

import (
	"crypto/sha256"
	"crypto/tls"
	"crypto/x509"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"sort"
	"strconv"
	"strings"
	"time"
)

// DefaultKeychainService names the macOS keychain item holding the Proxmox API
// token, matching the one pve-mcp writes so a machine set up for one is set up
// for both.
const DefaultKeychainService = "houseparty-proxmox"

// Proxmox reads guest inventory from one Proxmox VE node.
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

func (p *Proxmox) get(path string) (json.RawMessage, error) {
	const method = http.MethodGet
	req, err := http.NewRequest(method, p.BaseURL+"/api2/json"+path, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", "PVEAPIToken="+p.TokenID+"="+p.Token)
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
	raw, err := p.get(path)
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
