package cli

import (
	"testing"

	"houseparty/internal/providers"
	"houseparty/internal/registry"
)

func TestParseResourceName(t *testing.T) {
	cases := []struct {
		name                  string
		project, env, service string
		ok                    bool
	}{
		{"acme-prod-web", "acme", "prod", "web", true},
		{"globex-staging-api", "globex", "staging", "api", true},
		{"acme-prod-web-worker", "acme", "prod", "web-worker", true}, // service keeps dashes
		{"marketing-site", "", "", "", false},                        // only two segments
		{"single", "", "", "", false},
		{"-prod-web", "", "", "", false}, // empty project
	}
	for _, tc := range cases {
		p, e, s, ok := parseResourceName(tc.name)
		if ok != tc.ok || p != tc.project || e != tc.env || s != tc.service {
			t.Errorf("parseResourceName(%q) = (%q,%q,%q,%v), want (%q,%q,%q,%v)",
				tc.name, p, e, s, ok, tc.project, tc.env, tc.service, tc.ok)
		}
	}
}

func TestKindToRole(t *testing.T) {
	cases := map[string]registry.Role{
		"server":   registry.RoleApp,
		"web":      registry.RoleApp,
		"worker":   registry.RoleWorker,
		"postgres": registry.RolePostgres,
		"redis":    registry.RoleRedis,
		"unknown":  registry.RoleOther,
	}
	for kind, want := range cases {
		if got := kindToRole(kind); got != want {
			t.Errorf("kindToRole(%q) = %q, want %q", kind, got, want)
		}
	}
}

// Every service the importer generates must satisfy registry validation, so an
// --apply never produces a manifest that then fails to load.
func TestServiceFromResourceProducesValidManifests(t *testing.T) {
	resources := []providers.Resource{
		{Provider: "hetzner", ID: "42", Name: "acme-prod-web", Kind: "server", IPv4: "203.0.113.41"},
		{Provider: "vultr", ID: "v1", Name: "acme-prod-db", Kind: "postgres", IPv4: "203.0.113.42"},
		{Provider: "vultr", ID: "v2", Name: "acme-prod-cache", Kind: "redis"},
		{Provider: "render", ID: "srv-1", Name: "globex-prod-api", Kind: "web"},
		{Provider: "hetzner", ID: "99", Name: "globex-prod-batch", Kind: "worker", IPv4: "203.0.113.43"},
	}
	for _, r := range resources {
		_, _, service, ok := parseResourceName(r.Name)
		if !ok {
			t.Fatalf("fixture %q should parse", r.Name)
		}
		svc := serviceFromResource(r, service)
		env := &registry.Env{Project: "p", Env: "e", Services: []*registry.Service{svc}}
		if err := env.Validate(); err != nil {
			t.Errorf("%s (%s) produced an invalid manifest: %v (connect=%q host=%q role=%q)",
				r.Name, r.Kind, err, svc.Connect, svc.Host, svc.Role)
		}
		if svc.Provider != r.Provider || svc.ProviderID != r.ID {
			t.Errorf("%s: provider/id not carried: %+v", r.Name, svc)
		}
	}
}

// A render service carries no host from the provider; render-ssh must still
// validate (render is exempt from the host requirement).
func TestServiceFromResourceRenderNoHost(t *testing.T) {
	svc := serviceFromResource(providers.Resource{Provider: "render", ID: "srv", Name: "globex-prod-api", Kind: "web"}, "api")
	if svc.Connect != registry.ConnectRenderSSH {
		t.Errorf("render connect = %q, want render-ssh", svc.Connect)
	}
	env := &registry.Env{Project: "p", Env: "e", Services: []*registry.Service{svc}}
	if err := env.Validate(); err != nil {
		t.Errorf("render manifest invalid: %v", err)
	}
}
