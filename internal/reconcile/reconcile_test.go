package reconcile

import (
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
