package reconcile

import (
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/providers"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/workplace-protocols/tailnet"
)

func env() *registry.Env {
	return &registry.Env{
		Project: "acme", Env: "prod",
		Services: []*registry.Service{
			{Name: "web", Role: registry.RoleApp, Connect: registry.ConnectTailscaleSSH, Host: "acme-prod-web", Tags: []string{"tag:acme", "tag:prod"}},
			{Name: "db", Role: registry.RolePostgres, Connect: registry.ConnectProviderAPI, Provider: "render", ProviderID: "dpg-x"},
		},
	}
}

// scopeOf is the common case in these tests: the scope is the whole registry,
// so ownership is derived from the same envs. TestScopedRunDoesNotOrphanOther
// covers the case where they differ.
func scopeOf(envs ...*registry.Env) []*registry.Env { return envs }

func TestMissingHostIsError(t *testing.T) {
	in := Inputs{Status: &tailnet.Status{}} // empty tailnet
	rep := Run(scopeOf(env()), registry.Own(scopeOf(env())), in)
	if rep.Max() < SevError {
		t.Fatalf("expected an error finding, got max=%v", rep.Max())
	}
	var found bool
	for _, f := range rep.Findings {
		if f.Ref == "acme/prod/web" && f.Severity == SevError {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected web host-missing error, findings=%+v", rep.Findings)
	}
}

func TestOnlineHostIsOK(t *testing.T) {
	in := Inputs{Status: &tailnet.Status{
		Nodes: []*tailnet.Node{{Host: "acme-prod-web", Online: true, Addrs: []string{"100.64.0.1"}, Tags: []string{"tag:acme", "tag:prod"}}},
	}}
	rep := Run(scopeOf(env()), registry.Own(scopeOf(env())), in)
	if rep.Max() >= SevError {
		t.Fatalf("did not expect errors, got %+v", rep.Findings)
	}
}

func TestMissingTagIsWarn(t *testing.T) {
	in := Inputs{Status: &tailnet.Status{
		Nodes: []*tailnet.Node{{Host: "acme-prod-web", Online: true, Tags: []string{"tag:acme"}}}, // missing tag:prod
	}}
	rep := Run(scopeOf(env()), registry.Own(scopeOf(env())), in)
	var warned bool
	for _, f := range rep.Findings {
		if f.Severity == SevWarn && f.Ref == "acme/prod/web" {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("expected a tag-drift warning, findings=%+v", rep.Findings)
	}
}

func TestSuspendedProviderResourceWarns(t *testing.T) {
	in := Inputs{
		Status:    &tailnet.Status{Nodes: []*tailnet.Node{{Host: "acme-prod-web", Online: true, Tags: []string{"tag:acme", "tag:prod"}}}},
		Resources: []providers.Resource{{Provider: "render", ID: "dpg-x", Name: "acme-db", Kind: "postgres", Status: "suspended"}},
	}
	rep := Run(scopeOf(env()), registry.Own(scopeOf(env())), in)
	var warned bool
	for _, f := range rep.Findings {
		if f.Severity == SevWarn && f.Ref == "acme/prod/db" {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("expected suspended-resource warning, findings=%+v", rep.Findings)
	}
}

func TestUntrackedTaggedNodeIsInfo(t *testing.T) {
	in := Inputs{Status: &tailnet.Status{
		Nodes: []*tailnet.Node{
			{Host: "acme-prod-web", Online: true, Tags: []string{"tag:acme", "tag:prod"}},
			{Host: "mystery-box", Online: true, Tags: []string{"tag:unknown"}},
		},
	}}
	rep := Run(scopeOf(env()), registry.Own(scopeOf(env())), in)
	var info bool
	for _, f := range rep.Findings {
		if f.Severity == SevInfo && f.Ref == "mystery-box" {
			info = true
		}
	}
	if !info {
		t.Fatalf("expected untracked-node info, findings=%+v", rep.Findings)
	}
}

func TestUntaggedNodeNotFlagged(t *testing.T) {
	// A laptop/phone with no tags must not be nagged about.
	in := Inputs{Status: &tailnet.Status{
		Nodes: []*tailnet.Node{
			{Host: "acme-prod-web", Online: true, Tags: []string{"tag:acme", "tag:prod"}},
			{Host: "example-laptop", Online: true},
		},
	}}
	rep := Run(scopeOf(env()), registry.Own(scopeOf(env())), in)
	for _, f := range rep.Findings {
		if f.Ref == "example-laptop" {
			t.Fatalf("untagged personal node should not be flagged: %+v", f)
		}
	}
}

// Reconciling one env still sweeps the whole tailnet and every provider, so
// ownership must be judged against the whole registry. Judging it against the
// scope reported every other project as untracked drift — the more envs you
// had, the more noise a narrow `status` produced.
func TestScopedRunDoesNotOrphanOtherProjects(t *testing.T) {
	other := &registry.Env{
		Project: "globex", Env: "prod",
		Services: []*registry.Service{
			{Name: "web", Role: registry.RoleApp, Connect: registry.ConnectTailscaleSSH, Host: "globex-prod-web", Tags: []string{"tag:globex"}},
			{Name: "db", Role: registry.RolePostgres, Connect: registry.ConnectProviderAPI, Provider: "render", ProviderID: "dpg-globex"},
		},
	}
	in := Inputs{
		Status: &tailnet.Status{Nodes: []*tailnet.Node{
			{Host: "acme-prod-web", Online: true, Tags: []string{"tag:acme", "tag:prod"}},
			{Host: "globex-prod-web", Online: true, Tags: []string{"tag:globex"}},
		}},
		Resources: []providers.Resource{
			{Provider: "render", ID: "dpg-x", Name: "acme-db", Kind: "postgres"},
			{Provider: "render", ID: "dpg-globex", Name: "globex-db", Kind: "postgres"},
		},
	}

	// Scope: acme only. Claims: the whole registry.
	all := scopeOf(env(), other)
	rep := Run(scopeOf(env()), registry.Own(all), in)

	for _, f := range rep.Findings {
		if f.Ref == "globex-prod-web" || f.Ref == "globex-db" {
			t.Errorf("globex is in the registry but was reported untracked: %s", f.Message)
		}
	}
}

// The complement: something genuinely in no manifest is still reported when
// the run is scoped, or narrowing `status` would hide real drift.
func TestScopedRunStillReportsTrueOrphans(t *testing.T) {
	in := Inputs{
		Status: &tailnet.Status{Nodes: []*tailnet.Node{
			{Host: "acme-prod-web", Online: true, Tags: []string{"tag:acme", "tag:prod"}},
			{Host: "mystery-box", Online: true, Tags: []string{"tag:unknown"}},
		}},
		Resources: []providers.Resource{
			{Provider: "hetzner", ID: "999", Name: "forgotten-vps", Kind: "server"},
		},
	}
	rep := Run(scopeOf(env()), registry.Own(scopeOf(env())), in)

	var sawNode, sawResource bool
	for _, f := range rep.Findings {
		if f.Ref == "mystery-box" {
			sawNode = true
		}
		if f.Ref == "forgotten-vps" {
			sawResource = true
		}
	}
	if !sawNode {
		t.Error("an untagged-by-any-manifest tailnet node should still be reported")
	}
	if !sawResource {
		t.Error("a provider resource in no manifest should still be reported")
	}
}

// A service on a provider that was never queried must not be reported as
// deleted. With one provider configured and another not — the normal case once
// inventory can come from a gateway per-provider — the unchecked provider's
// services would otherwise all be flagged as gone.
func TestUncheckedProviderIsNotReportedMissing(t *testing.T) {
	env := &registry.Env{
		Project: "globex", Env: "prod",
		Services: []*registry.Service{
			{Name: "api", Role: registry.RoleApp, Connect: registry.ConnectRenderSSH, Provider: "render", ProviderID: "srv-1"},
			{Name: "box", Role: registry.RoleApp, Connect: registry.ConnectTailscaleSSH, Provider: "vultr", ProviderID: "v-1", Host: "globex-prod-box"},
		},
	}
	in := Inputs{
		// Vultr was gathered; render was not. The vultr box is genuinely gone.
		Resources:        []providers.Resource{},
		ProvidersChecked: []string{"vultr"},
		ProvidersSkipped: []string{"render (set RENDER_API_KEY)"},
	}
	rep := Run(scopeOf(env), registry.Own(scopeOf(env)), in)

	for _, f := range rep.Findings {
		if f.Ref == "globex/prod/api" && f.Severity == SevError {
			t.Errorf("render was never queried, so its service cannot be known missing: %s", f.Message)
		}
	}
	// The checked provider still reports its genuinely-absent resource.
	var sawVultr bool
	for _, f := range rep.Findings {
		if f.Ref == "globex/prod/box" && f.Severity == SevError {
			sawVultr = true
		}
	}
	if !sawVultr {
		t.Error("a resource missing from a provider that WAS checked must still be an error")
	}
}

// VMs 9113 and 9121 were cloned from a template sealed without clearing
// /var/lib/tailscale, so both carry one node key and report one address. The
// tailnet only ever shows one node there: whichever booted last re-registered
// the key, and the other silently stopped being reachable.
func TestSharedTailnetAddressIsError(t *testing.T) {
	in := Inputs{Guests: []Guest{
		{Provider: "proxmox", ID: "9113", Name: "dev-example-green", Hostname: "example-green-dev-machine", TailnetAddr: "198.51.100.14"},
		{Provider: "proxmox", ID: "9121", Name: "dev-example-blue", Hostname: "example-blue-dev-machine", TailnetAddr: "198.51.100.14"},
	}}
	rep := Run(nil, registry.Own(nil), in)

	var found bool
	for _, f := range rep.Findings {
		if f.Severity == SevError && f.Ref == "198.51.100.14" {
			found = true
			// Both guests have to be named: the operator's next move is picking
			// which one keeps the key.
			if !strings.Contains(f.Message, "9113") || !strings.Contains(f.Message, "9121") {
				t.Errorf("finding must name both guests, got %q", f.Message)
			}
		}
	}
	if !found {
		t.Fatalf("expected a shared-address error, findings=%+v", rep.Findings)
	}
}

// VM 9107 still runs tailscaled at 100.127.255.1, but the tailnet deleted the
// node: `tailscale whois` says "peer not found". A node with no netmap gets no
// MagicDNS, which surfaces as unresolvable *.ts.net names on a box whose own
// DNS config is entirely correct.
func TestGuestAddressNoNodeClaimsIsError(t *testing.T) {
	in := Inputs{
		Status: &tailnet.Status{Nodes: []*tailnet.Node{
			{Host: "example-workstation", Online: true, Addrs: []string{"198.51.100.18"}, Tags: []string{"tag:dev-vm"}},
		}},
		Guests: []Guest{{Provider: "proxmox", ID: "9107", Name: "dev-example-blue", TailnetAddr: "100.127.255.1"}},
	}
	rep := Run(nil, registry.Own(nil), in)

	var found bool
	for _, f := range rep.Findings {
		if f.Severity == SevError && f.Ref == "dev-example-blue" {
			found = true
		}
	}
	if !found {
		t.Fatalf("expected an orphaned-address error, findings=%+v", rep.Findings)
	}
}

// VM 9107 is dev-example-blue in Proxmox and in the manifest, but the OS on it calls
// itself example-blue-dev-machine, so that is the name it registers under.
func TestGuestHostnameDisagreesWithManifestWarns(t *testing.T) {
	env := &registry.Env{
		Project: "example-lab", Env: "prod",
		Services: []*registry.Service{
			{Name: "example-blue", Role: registry.RoleMachine, Connect: registry.ConnectTailscaleSSH, Host: "dev-example-blue", Provider: "proxmox", ProviderID: "9107"},
		},
	}
	in := Inputs{Guests: []Guest{
		{Provider: "proxmox", ID: "9107", Name: "dev-example-blue", Hostname: "example-blue-dev-machine"},
	}}
	rep := Run(scopeOf(env), registry.Own(scopeOf(env)), in)

	var warned bool
	for _, f := range rep.Findings {
		if f.Severity == SevWarn && f.Ref == "example-lab/prod/example-blue" {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("expected a hostname-drift warning, findings=%+v", rep.Findings)
	}
}

// The stronger case: two live machines answering to one name, whatever the
// manifests say about either.
func TestSharedHostnameIsWarn(t *testing.T) {
	in := Inputs{Guests: []Guest{
		{Provider: "proxmox", ID: "9107", Name: "dev-example-blue", Hostname: "example-blue-dev-machine"},
		{Provider: "proxmox", ID: "9121", Name: "dev-machine", Hostname: "example-blue-dev-machine"},
	}}
	rep := Run(nil, registry.Own(nil), in)

	var warned bool
	for _, f := range rep.Findings {
		if f.Severity == SevWarn && f.Ref == "example-blue-dev-machine" {
			warned = true
		}
	}
	if !warned {
		t.Fatalf("expected a duplicate-hostname warning, findings=%+v", rep.Findings)
	}
}

// A guest whose hostname matches its manifest and whose address the tailnet
// still claims is the ordinary case, and must produce nothing.
func TestHealthyGuestNotFlagged(t *testing.T) {
	env := &registry.Env{
		Project: "example-lab", Env: "prod",
		Services: []*registry.Service{
			// The manifest may name the host as a FQDN; that is the same host.
			{Name: "box", Role: registry.RoleMachine, Connect: registry.ConnectTailscaleSSH, Host: "example-lab-prod-box.tailnet.example.net", Provider: "proxmox", ProviderID: "9113"},
		},
	}
	in := Inputs{
		Status: &tailnet.Status{Nodes: []*tailnet.Node{
			{Host: "example-lab-prod-box", Online: true, Addrs: []string{"100.64.0.1"}, Tags: []string{"tag:dev-vm"}},
		}},
		Guests: []Guest{
			{Provider: "proxmox", ID: "9113", Name: "example-lab-prod-box", Hostname: "example-lab-prod-box", TailnetAddr: "100.64.0.1"},
		},
	}
	rep := Run(scopeOf(env), registry.Own(scopeOf(env)), in)

	if rep.Max() >= SevWarn {
		t.Fatalf("a guest agreeing with its manifest and the tailnet is not drift: %+v", rep.Findings)
	}
}

// A guest the agent could not be reached on reports neither hostname nor
// address. Two of those are not two machines sharing an identity, and one of
// them is not a machine whose node key was deleted — silence is not evidence.
func TestGuestWithNoReadingsNotFlagged(t *testing.T) {
	in := Inputs{
		Status: &tailnet.Status{},
		Guests: []Guest{
			{Provider: "proxmox", ID: "9113", Name: "dev-example-green"},
			{Provider: "proxmox", ID: "9121", Name: "dev-example-blue"},
		},
	}
	rep := Run(nil, registry.Own(nil), in)

	if len(rep.Findings) != 0 {
		t.Fatalf("guests with nothing read from them must produce no findings, got %+v", rep.Findings)
	}
}

// example-ops/prod names its VMs by address: core by its tailnet IP, web by its
// LAN IP. Neither may be reported as untracked, and the per-service nodes the
// health checks call belong to those services too.
func TestNodesClaimedByAddressGuestAndHealthHost(t *testing.T) {
	wp := &registry.Env{
		Project: "example-ops", Env: "prod",
		Services: []*registry.Service{
			{Name: "notifications", Host: "198.51.100.12", Health: &registry.Health{HTTP: "https://notifications.tailnet.example.net/healthz"}},
			{Name: "web-machine", Provider: "proxmox", ProviderID: "9131", Host: "192.0.2.43"},
		},
	}
	in := Inputs{
		Status: &tailnet.Status{Nodes: []*tailnet.Node{
			{Host: "example-ops-prod-main", Online: true, Addrs: []string{"198.51.100.12"}, Tags: []string{"tag:internal"}},
			{Host: "example-ops-prod-web", Online: true, Addrs: []string{"198.51.100.15"}, Tags: []string{"tag:internal"}},
			{Host: "notifications", Online: true, Addrs: []string{"198.51.100.16"}, Tags: []string{"tag:internal-svc"}},
			{Host: "stray", Online: true, Addrs: []string{"198.51.100.17"}, Tags: []string{"tag:internal"}},
		}},
		Guests: []Guest{{Provider: "proxmox", ID: "9131", TailnetAddr: "198.51.100.15"}},
	}
	scope := []*registry.Env{wp}
	rep := Run(scope, registry.Own(scope), in)
	untracked := map[string]bool{}
	for _, f := range rep.Findings {
		if strings.Contains(f.Message, "not in any manifest") {
			untracked[f.Ref] = true
		}
	}
	for _, h := range []string{"example-ops-prod-main", "example-ops-prod-web", "notifications"} {
		if untracked[h] {
			t.Errorf("%s reported untracked; findings=%+v", h, rep.Findings)
		}
	}
	if !untracked["stray"] {
		t.Errorf("stray node not reported; findings=%+v", rep.Findings)
	}
}
