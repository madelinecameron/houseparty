package reconcile

import (
	"testing"

	"example.invalid/legacy/fabric/tailnet"
	"houseparty/internal/providers"
	"houseparty/internal/registry"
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

func TestMissingHostIsError(t *testing.T) {
	in := Inputs{Status: &tailnet.Status{}} // empty tailnet
	rep := Run([]*registry.Env{env()}, in)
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
	rep := Run([]*registry.Env{env()}, in)
	if rep.Max() >= SevError {
		t.Fatalf("did not expect errors, got %+v", rep.Findings)
	}
}

func TestMissingTagIsWarn(t *testing.T) {
	in := Inputs{Status: &tailnet.Status{
		Nodes: []*tailnet.Node{{Host: "acme-prod-web", Online: true, Tags: []string{"tag:acme"}}}, // missing tag:prod
	}}
	rep := Run([]*registry.Env{env()}, in)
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
	rep := Run([]*registry.Env{env()}, in)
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
	rep := Run([]*registry.Env{env()}, in)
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
	rep := Run([]*registry.Env{env()}, in)
	for _, f := range rep.Findings {
		if f.Ref == "example-laptop" {
			t.Fatalf("untagged personal node should not be flagged: %+v", f)
		}
	}
}
