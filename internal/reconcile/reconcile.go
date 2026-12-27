// Package reconcile diffs the declarative registry (intent) against live
// reality (Tailscale nodes + provider inventory) and reports drift. The
// registry always wins as the source of truth; reconcile never mutates
// anything — it only tells you where the world disagrees with the manifests.
package reconcile

import (
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/providers"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/workplace-protocols/tailnet"
)

// Severity ranks a finding.
type Severity int

const (
	SevOK Severity = iota
	SevInfo
	SevWarn
	SevError
)

func (s Severity) String() string {
	switch s {
	case SevOK:
		return "ok"
	case SevInfo:
		return "info"
	case SevWarn:
		return "warn"
	default:
		return "error"
	}
}

// MarshalJSON renders severity as its label rather than an opaque integer.
func (s Severity) MarshalJSON() ([]byte, error) {
	return []byte(`"` + s.String() + `"`), nil
}

// Finding is a single reconciled observation.
type Finding struct {
	Severity Severity `json:"severity"`
	Ref      string   `json:"ref"` // service/env ref or resource name it concerns
	Message  string   `json:"message"`
}

// Report is the full set of findings plus what could not be checked.
type Report struct {
	Findings   []Finding `json:"findings"`
	Unchecked  []string  `json:"unchecked"`   // e.g. "tailscale (not installed)", "vultr (set VULTR_API_KEY)"
	SourcesRun []string  `json:"sources_run"` // which live sources were actually consulted
	// Observations and CheckGaps are the live-infrastructure view: intent next
	// to what was observed, and what could not be checked.
	Observations []Observation `json:"observations"`
	CheckGaps    []CheckGap    `json:"check_gaps"`
}

// Inputs bundles the live state to reconcile against. Any field may be nil,
// in which case the corresponding checks are skipped and noted as unchecked.
type Inputs struct {
	Status    *tailnet.Status
	Resources []providers.Resource
	// ProvidersSkipped are provider names whose creds were absent.
	ProvidersSkipped []string
	// ProvidersChecked names the providers whose inventory is present in
	// Resources. Empty means "assume everything in Resources is complete",
	// which keeps older callers and tests behaving as before.
	ProvidersChecked []string
	TailscaleSkipped string // non-empty reason if tailscale was not consulted
	// Guests are per-machine identity readings, which the provider inventory
	// cannot carry: a Resource describes the thing you rent, and these describe
	// what is running inside it. The caller gathers them — on Proxmox from the
	// QEMU guest agent's get-host-name and network-get-interfaces — and leaves
	// any field it could not read empty, which skips that field's checks.
	Guests []Guest
	// GuestsUnavailable names providers whose guest readings were attempted and
	// failed, so a guest without details is not read as one with no agent.
	GuestsUnavailable []string
	// Telemetry is the fleet telemetry reading; nil when it was not read.
	Telemetry *Telemetry
	// TelemetrySkipped says why Telemetry is nil.
	TelemetrySkipped string
	// Now is when the live sources were read; zero means the current time.
	Now time.Time
}

// Guest is what one live machine says about its own identity: the hostname its
// OS answers to, and the address it is actually using on the tailnet.
//
// Both are gathered per guest rather than read off the tailnet, because the
// drift worth catching is exactly where the two disagree — a guest holding an
// address the tailnet no longer knows, or two guests holding one address, are
// invisible to anything that only reads `tailscale status`.
type Guest struct {
	Provider string // matches Resource.Provider and Service.Provider
	ID       string // matches Resource.ID and Service.ProviderID
	Name     string // the name the hypervisor knows the guest by
	Hostname string // the hostname the guest's OS reports
	// TailnetAddr is the address on the guest's tailscale interface, empty if
	// it is not running tailscaled.
	TailnetAddr string
}

// label names a guest the way an operator looks it up.
func (g Guest) label() string {
	if g.Name != "" {
		return g.Name
	}
	return g.Provider + "/" + g.ID
}

// describe names a guest and where it lives, for a message that has to be
// actionable on its own: two guests sharing an identity are only separable by
// their provider ids.
func (g Guest) describe() string {
	if g.Name == "" {
		return g.Provider + " " + g.ID
	}
	return fmt.Sprintf("%s (%s %s)", g.Name, g.Provider, g.ID)
}

// guest returns the gathered reading for a service's provider resource, if the
// caller gathered one.
func (in Inputs) guest(provider, id string) *Guest {
	if id == "" {
		return nil
	}
	for i := range in.Guests {
		if in.Guests[i].Provider == provider && in.Guests[i].ID == id {
			return &in.Guests[i]
		}
	}
	return nil
}

// checked reports whether a provider's inventory was actually gathered, and so
// whether a missing resource means the resource is gone rather than unlooked-for.
func (in Inputs) checked(provider string) bool {
	if len(in.ProvidersChecked) == 0 {
		return true
	}
	for _, p := range in.ProvidersChecked {
		if p == provider {
			return true
		}
	}
	return false
}

func (r *Report) add(sev Severity, ref, msg string) {
	r.Findings = append(r.Findings, Finding{Severity: sev, Ref: ref, Message: msg})
}

// Max returns the highest severity in the report (SevOK if empty).
func (r *Report) Max() Severity {
	m := SevOK
	for _, f := range r.Findings {
		if f.Severity > m {
			m = f.Severity
		}
	}
	return m
}

// Run reconciles scope against live inputs. Pass a single env for
// `status <project> <env>`, or every env for a full sweep.
//
// claims is what the *whole* registry accounts for, which is not the same as
// scope: reconciling one env still sweeps every live node and resource, and
// another project's database is that project's, not untracked. Passing the
// scope here instead would report the rest of the fleet as drift. Nil means
// "nothing is claimed", so callers narrowing the scope must build it from the
// full registry — see registry.Own.
func Run(scope []*registry.Env, claims *registry.Ownership, in Inputs) *Report {
	rep := &Report{}
	if in.Status != nil {
		rep.SourcesRun = append(rep.SourcesRun, "tailscale")
	} else if in.TailscaleSkipped != "" {
		rep.Unchecked = append(rep.Unchecked, "tailscale ("+in.TailscaleSkipped+")")
	}
	if in.Resources != nil || len(in.ProvidersSkipped) == 0 {
		rep.SourcesRun = append(rep.SourcesRun, "providers")
	}
	for _, s := range in.ProvidersSkipped {
		rep.Unchecked = append(rep.Unchecked, s)
	}

	if claims == nil {
		claims = registry.Own(nil)
	}

	for _, env := range scope {
		for _, svc := range env.Services {
			ref := registry.Ref{Project: env.Project, Env: env.Env, Service: svc.Name}.String()
			reconcileService(rep, env, svc, ref, in)
		}
	}

	// Untracked reality: things that exist but no manifest references.
	if in.Status != nil {
		guestAddrs := claimedGuestAddrs(claims, in.Guests)
		for _, n := range in.Status.Nodes {
			if n.Host == "" {
				continue
			}
			if _, claimed := claims.Node(n.Host, n.Addrs); claimed {
				continue
			}
			if anyIn(n.Addrs, guestAddrs) {
				continue
			}
			// Only flag nodes that look like project infra (carry a tag), to
			// avoid nagging about laptops and phones.
			if len(n.Tags) > 0 {
				rep.add(SevInfo, n.Host, fmt.Sprintf("tailnet node %q (tags %s) is not in any manifest", n.Host, strings.Join(n.Tags, ",")))
			}
		}
	}
	for _, res := range in.Resources {
		if _, claimed := claims.Resource(res.Provider, res.ID); claimed {
			continue
		}
		// A cluster reported as one resource is N machines, and an unclaimed
		// one costs N times what its line suggests. Saying so here is the
		// difference between "adopt this sometime" and "this is the biggest
		// thing you are not tracking".
		desc := res.Kind
		if res.Units > 1 {
			desc = fmt.Sprintf("%s, %d nodes", res.Kind, res.Units)
		}
		rep.add(SevInfo, res.Name, fmt.Sprintf("%s resource %q (%s) is not in any manifest", res.Provider, res.Name, desc))
	}

	// Identity checks sweep every guest, not just the ones in scope: a shared
	// node key or a duplicated hostname is a collision between two machines,
	// and half a collision is not a finding.
	checkSharedTailnetAddrs(rep, in.Guests)
	if in.Status != nil {
		checkOrphanedTailnetAddrs(rep, in.Status, in.Guests)
	}
	checkSharedHostnames(rep, in.Guests)

	observe(rep, scope, in)

	sort.SliceStable(rep.Findings, func(i, j int) bool {
		if rep.Findings[i].Severity != rep.Findings[j].Severity {
			return rep.Findings[i].Severity > rep.Findings[j].Severity
		}
		return rep.Findings[i].Ref < rep.Findings[j].Ref
	})
	return rep
}

// claimedGuestAddrs is the tailnet address of every guest whose provider
// resource a manifest claims. A manifest that names a guest by its LAN address
// still owns the tailnet node that guest runs.
func claimedGuestAddrs(claims *registry.Ownership, guests []Guest) map[string]bool {
	addrs := map[string]bool{}
	for _, g := range guests {
		if g.TailnetAddr == "" || g.ID == "" {
			continue
		}
		if _, ok := claims.Resource(g.Provider, g.ID); ok {
			addrs[g.TailnetAddr] = true
		}
	}
	return addrs
}

func anyIn(list []string, set map[string]bool) bool {
	for _, v := range list {
		if set[v] {
			return true
		}
	}
	return false
}

func reconcileService(rep *Report, env *registry.Env, svc *registry.Service, ref string, in Inputs) {
	// Tailscale checks for host-bound services.
	if tail := in.readTailnet(svc); tail != nil && in.Status != nil {
		switch node := tail.Node; {
		case node == nil:
			rep.add(SevError, ref, fmt.Sprintf("host %q not found in tailnet", svc.Host))
		case !node.Online:
			rep.add(SevWarn, ref, fmt.Sprintf("host %q is offline (last seen %s)", svc.Host, node.LastSeen.Format("2006-01-02 15:04")))
		default:
			rep.add(SevOK, ref, fmt.Sprintf("host %q online at %s", svc.Host, strings.Join(node.Addrs, ",")))
			checkTags(rep, ref, svc, node)
		}
	}

	// Provider checks for services with a known provider id — but only for
	// providers whose inventory was actually gathered. Absence is only evidence
	// of deletion if we looked: with one provider configured and another not,
	// every service on the unchecked provider would otherwise be reported as
	// deleted, which is both alarming and wrong.
	if svc.ProviderID != "" && in.consulted(svc.Provider) {
		prov := in.readProvider(svc.Provider, svc.ProviderID, svc.Name, false)
		if prov.Res == nil {
			rep.add(SevError, ref, fmt.Sprintf("%s resource %s (id %s) declared in manifest no longer exists", svc.Provider, svc.Name, svc.ProviderID))
		} else if isDown(prov.Res.Status) {
			rep.add(SevWarn, ref, fmt.Sprintf("%s resource %q is %s", svc.Provider, prov.Res.Name, prov.Res.Status))
		}
	}

	checkHostname(rep, ref, svc, in.guest(svc.Provider, svc.ProviderID))
}

func checkTags(rep *Report, ref string, svc *registry.Service, node *tailnet.Node) {
	if len(svc.Tags) == 0 {
		return
	}
	have := map[string]bool{}
	for _, t := range node.Tags {
		have[t] = true
	}
	var missing []string
	for _, want := range svc.Tags {
		if !have[want] {
			missing = append(missing, want)
		}
	}
	if len(missing) > 0 {
		rep.add(SevWarn, ref, fmt.Sprintf("node %q is missing tags %s (run `houseparty tags`)", svc.Host, strings.Join(missing, ",")))
	}
}

// checkHostname compares the hostname a guest's OS reports against the host the
// manifest declares. Service.Host is the intended MagicDNS short name — what
// `join`, `tags` and every lookup use — and a guest that calls itself something
// else registers under that other name instead, leaving the declared one
// pointing at nothing, or at whichever machine got there first.
func checkHostname(rep *Report, ref string, svc *registry.Service, g *Guest) {
	if g == nil || g.Hostname == "" || svc.Host == "" {
		return
	}
	want := registry.ShortHost(svc.Host)
	if strings.EqualFold(registry.ShortHost(g.Hostname), want) {
		return
	}
	rep.add(SevWarn, ref, fmt.Sprintf("guest %s reports hostname %q but the manifest declares host %q (run `hostnamectl set-hostname %s` on the guest, or correct the manifest)",
		g.describe(), g.Hostname, svc.Host, want))
}

// checkSharedTailnetAddrs finds guests that resolve to the same tailnet
// address. Two machines cannot hold one tailnet identity: the address belongs
// to a node key, so whichever guest boots last re-registers that key and evicts
// the other, and both are then unreachable under the name the operator has —
// one because it lost the key, one because nothing points at it any more. The
// usual cause is a template sealed without clearing /var/lib/tailscale, which
// gives every clone the same key, so the collision is between clones and not
// between a guest and its own manifest.
func checkSharedTailnetAddrs(rep *Report, guests []Guest) {
	order, byAddr := groupGuests(guests, func(g Guest) string { return g.TailnetAddr })
	for _, addr := range order {
		sharing := byAddr[addr]
		if len(sharing) < 2 {
			continue
		}
		rep.add(SevError, addr, fmt.Sprintf("%s share tailnet address %s: they carry one node key, so the last to boot evicts the others (run `tailscale logout` then `tailscale up` on all but one, and reseal the template with /var/lib/tailscale cleared)",
			describeAll(sharing), addr))
	}
}

// checkOrphanedTailnetAddrs is the mirror of the untracked-node sweep in Run:
// that one finds a tailnet node no manifest claims, this one finds a guest
// holding an address no tailnet node claims. The node key was deleted out from
// under a machine still running tailscaled, which leaves it with no netmap —
// no MagicDNS, no peer list — while every setting on the box still reads
// correct, so the failure surfaces as unresolvable tailnet hostnames rather
// than as anything about Tailscale.
func checkOrphanedTailnetAddrs(rep *Report, status *tailnet.Status, guests []Guest) {
	claimed := map[string]bool{}
	for _, n := range append([]*tailnet.Node{status.Self}, status.Nodes...) {
		if n == nil {
			continue
		}
		for _, addr := range n.Addrs {
			claimed[addr] = true
		}
	}
	for _, g := range guests {
		if g.TailnetAddr == "" || claimed[g.TailnetAddr] {
			continue
		}
		rep.add(SevError, g.label(), fmt.Sprintf("%s runs tailscaled at %s but no tailnet node claims that address: its node key was deleted, so it has no netmap and cannot resolve MagicDNS names (run `tailscale up --force-reauth` on the guest)",
			g.describe(), g.TailnetAddr))
	}
}

// checkSharedHostnames finds two live machines answering to one name. Unlike a
// shared address this does not evict anybody — the tailnet suffixes the loser —
// but every short-name lookup then reaches whichever box registered first, and
// which one that is changes on a reboot.
func checkSharedHostnames(rep *Report, guests []Guest) {
	order, byHost := groupGuests(guests, func(g Guest) string { return g.Hostname })
	for _, host := range order {
		sharing := byHost[host]
		if len(sharing) < 2 {
			continue
		}
		rep.add(SevWarn, host, fmt.Sprintf("%s all report hostname %q: MagicDNS gives the name to one of them and suffixes the rest, so short-name lookups reach whichever registered first (rename all but one with `hostnamectl set-hostname`)",
			describeAll(sharing), host))
	}
}

// groupGuests buckets guests by a key, skipping the ones with no value for it,
// and returns the keys in first-seen order so findings do not reshuffle between
// runs over identical input.
func groupGuests(guests []Guest, key func(Guest) string) ([]string, map[string][]Guest) {
	var order []string
	byKey := map[string][]Guest{}
	for _, g := range guests {
		k := key(g)
		if k == "" {
			continue
		}
		if _, seen := byKey[k]; !seen {
			order = append(order, k)
		}
		byKey[k] = append(byKey[k], g)
	}
	return order, byKey
}

func describeAll(guests []Guest) string {
	out := make([]string, 0, len(guests))
	for _, g := range guests {
		out = append(out, g.describe())
	}
	return strings.Join(out, ", ")
}

// needsTailnet reports whether a service's host should be a tailnet member.
func needsTailnet(svc *registry.Service) bool {
	switch svc.Connect {
	case registry.ConnectTailscaleSSH:
		return true
	case registry.ConnectSSH:
		// Plain ssh may target a tailnet host by MagicDNS name, but we can't be
		// sure; only check if the host has no dots (looks like a short name).
		return !strings.Contains(svc.Host, ".")
	default:
		return false
	}
}

func isDown(status string) bool {
	switch strings.ToLower(status) {
	case "running", "active", "available", "ok", "online", "":
		return false
	default:
		return true
	}
}
