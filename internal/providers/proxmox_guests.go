package providers

import (
	"fmt"
	"net/netip"
	"net/url"
	"strconv"
	"strings"
	"time"
)

// GuestReading is what one live machine reports about its own identity, as
// opposed to what the provider reports about the box it runs in. A Resource
// describes the thing you rent; this describes what is running inside it.
//
// Every field but Provider and ID is best-effort. A guest that is stopped, or
// still booting, or built from an image with no agent in it answers nothing,
// and that is a normal state rather than a failure — the reading comes back
// with whatever could be read and the rest empty.
type GuestReading struct {
	Provider    string // matches Resource.Provider
	ID          string // matches Resource.ID
	Name        string // the name the hypervisor knows the guest by
	Hostname    string // the hostname the guest's OS reports
	TailnetAddr string // the address on the guest's tailscale interface
}

// GuestReader is implemented by the providers that can see inside the machines
// they host. Only Proxmox can: it is the local hypervisor, so there is a guest
// agent to ask. A rented box is opaque from the outside — the API knows the
// instance, not the operating system on it — so every other provider is simply
// not a GuestReader, and a fleet without a Proxmox node reads no guests at all.
type GuestReader interface {
	ReadGuests() ([]GuestReading, error)
}

// GatherGuests reads guest identity from whichever active providers can report
// it, collecting per-provider errors rather than failing the sweep — the same
// contract as Gather. Providers that cannot report identity are skipped
// silently: not being able to see inside a rented box is the normal case, not
// something to warn about on every status run.
func GatherGuests(provs []Provider) (readings []GuestReading, errs []error) {
	for _, p := range provs {
		r, ok := p.(GuestReader)
		if !ok {
			continue
		}
		got, err := r.ReadGuests()
		if err != nil {
			errs = append(errs, fmt.Errorf("%s guests: %w", p.Name(), err))
			continue
		}
		readings = append(readings, got...)
	}
	return readings, errs
}

// proxmoxGuestBudget bounds a whole sweep of agent calls. Each guest costs two
// round-trips, and a running guest whose agent is wedged holds one until the
// HTTP client gives up, so a large node could otherwise turn a status run into
// a multi-minute wait. Past the budget the remaining guests are still reported,
// with only what /cluster/resources already said about them.
const proxmoxGuestBudget = 45 * time.Second

// ReadGuests asks the QEMU guest agent what each guest calls itself and what
// address it holds on the tailnet.
//
// Templates are excluded for the same reason List excludes them: a template is
// an image, not a machine, and the identity baked into one is not a live
// identity in collision with anything. Stopped guests and containers keep their
// hypervisor-side name and nothing else — there is no agent to ask, and an
// unreadable guest is never an error here.
func (p *Proxmox) ReadGuests() ([]GuestReading, error) {
	guests, err := p.guests()
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(proxmoxGuestBudget)
	out := make([]GuestReading, 0, len(guests))
	for _, g := range guests {
		if g.Template == 1 {
			continue
		}
		r := GuestReading{Provider: "proxmox", ID: strconv.Itoa(g.VMID), Name: g.Name}
		if g.Type == "qemu" && g.Status == "running" && time.Now().Before(deadline) {
			r.Hostname = p.agentHostname(g.Node, g.VMID)
			r.TailnetAddr = p.agentTailnetAddr(g.Node, g.VMID)
		}
		out = append(out, r)
	}
	return out, nil
}

func agentPath(node string, vmid int, command string) string {
	return fmt.Sprintf("/nodes/%s/qemu/%d/agent/%s", url.PathEscape(node), vmid, command)
}

// agentHostname reads the guest's own idea of its hostname. Any failure is an
// empty string: the agent not answering says nothing about the guest's
// identity, and reporting "" lets the caller skip the checks that need it
// rather than assert something false.
func (p *Proxmox) agentHostname(node string, vmid int) string {
	var reply struct {
		Result struct {
			HostName string `json:"host-name"`
		} `json:"result"`
	}
	if err := p.getInto(agentPath(node, vmid, "get-host-name"), &reply); err != nil {
		return ""
	}
	return strings.TrimSpace(reply.Result.HostName)
}

// tailnetRange is the CGNAT block Tailscale assigns out of.
var tailnetRange = netip.MustParsePrefix("100.64.0.0/10")

// agentTailnetAddr picks the guest's tailnet address, which is the opposite
// selection from firstRoutableIPv4: that one wants the LAN address and skips
// the tailscale interface, this one wants only the tailscale interface.
//
// The interface name is required rather than merely scanning for a 100.64/10
// address, because that block is also what carrier-grade NAT hands out — an
// address there is only certainly a tailnet address when it sits on the
// interface tailscaled owns.
func (p *Proxmox) agentTailnetAddr(node string, vmid int) string {
	var reply struct {
		Result []struct {
			Name        string `json:"name"`
			IPAddresses []struct {
				Type    string `json:"ip-address-type"`
				Address string `json:"ip-address"`
			} `json:"ip-addresses"`
		} `json:"result"`
	}
	if err := p.getInto(agentPath(node, vmid, "network-get-interfaces"), &reply); err != nil {
		return ""
	}
	for _, iface := range reply.Result {
		if !strings.HasPrefix(iface.Name, "tailscale") {
			continue
		}
		for _, a := range iface.IPAddresses {
			if a.Type != "ipv4" {
				continue
			}
			if ip, err := netip.ParseAddr(a.Address); err == nil && tailnetRange.Contains(ip) {
				return a.Address
			}
		}
	}
	return ""
}
