package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/providers"
	"github.com/madelinecameron/houseparty/internal/registry"
)

func TestImportApplyReportsWriteErrorsAfterProgress(t *testing.T) {
	bin := t.TempDir()
	aws := `#!/bin/sh
case "$1" in
  ec2) printf '%s\n' '{"Reservations":[{"Instances":[{"InstanceId":"i-1","Tags":[{"Key":"Name","Value":"acme-prod-worker"}]},{"InstanceId":"i-2","Tags":[{"Key":"Name","Value":"beta-prod-worker"}]}]}]}' ;;
  rds) printf '%s\n' '{"DBInstances":[]}' ;;
  *) exit 1 ;;
esac
`
	if err := os.WriteFile(filepath.Join(bin, "aws"), []byte(aws), 0o700); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin)
	t.Setenv("HOUSEPARTY_AWS_PROFILES", "fixture")
	t.Setenv("HOUSEPARTY_AWS_REGIONS", "us-east-1")

	for _, format := range []string{"text", "json"} {
		t.Run(format, func(t *testing.T) {
			ctx, path, before := registrationContext(t)
			ctx.JSON = format == "json"
			lock := filepath.Join(filepath.Dir(path), ".prod.yaml.lock")
			if err := os.WriteFile(lock, nil, 0o600); err != nil {
				t.Fatal(err)
			}
			err := runImport(ctx, []string{"aws", "--apply"})
			if err == nil || !strings.Contains(err.Error(), "registration lock") {
				t.Fatalf("apply returned %v", err)
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != before {
				t.Fatalf("locked manifest changed: %v", err)
			}
			if _, err := os.Stat(filepath.Join(ctx.Cfg.RegistryPath, "beta", "prod.yaml")); err != nil {
				t.Fatalf("the second environment was not applied: %v", err)
			}
			out := ctx.Out.(*bytes.Buffer)
			if ctx.JSON {
				var plan importPlan
				if err := json.Unmarshal(out.Bytes(), &plan); err != nil {
					t.Fatal(err)
				}
				if len(plan.Imported) != 2 || plan.Imported[0].Applied || !plan.Imported[1].Applied {
					t.Fatalf("import plan = %+v", plan)
				}
			} else if !strings.Contains(out.String(), "written") || !strings.Contains(out.String(), "skipped") {
				t.Fatalf("apply did not report progress: %s", out.String())
			}
		})
	}
}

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

		// The project may contain dashes; the environment segment ends it.
		{"solarcity-acme-prod-service", "solarcity-acme", "prod", "service", true},
		{"a-b-c-d-dev-web", "a-b-c-d", "dev", "web", true},
		{"acme-internal-api", "acme", "internal", "api", true},

		// A name with no environment segment is skipped, not guessed at. This is
		// the case the old positional split invented a project for.
		{"dev-example-game", "", "", "", false},
		{"vm-template-v1", "", "", "", false},
		{"solarcity-acme", "", "", "", false},

		// The first environment wins, so a service may be named for one.
		{"acme-prod-dev-box", "acme", "prod", "dev-box", true},
		// ...and a project may not start with one, since that leaves it empty.
		{"prod-tools-prod-api", "prod-tools", "prod", "api", true},
		// The last segment is the service, so it is never read as the env.
		{"globex-widget-prod", "", "", "", false},
	}
	for _, tc := range cases {
		p, e, s, ok := parseResourceName(tc.name, config.DefaultEnvironments)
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
		_, _, service, ok := parseResourceName(r.Name, config.DefaultEnvironments)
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

// Render app/worker services get a source with revision_from=render-api so
// provenance can read the deployed commit; managed render DBs do not.
func TestServiceFromResourceSetsRenderSource(t *testing.T) {
	web := serviceFromResource(providers.Resource{
		Provider: "render", ID: "srv-1", Name: "globex-prod-api", Kind: "web",
		Repo: "https://github.com/globex/api", Branch: "main",
	}, "api")
	if web.Source == nil || web.Source.RevisionFrom != registry.RevisionFromRenderAPI || web.Source.Repo != "https://github.com/globex/api" {
		t.Errorf("render app source = %+v, want repo + revision_from=render-api", web.Source)
	}
	// The generated source must be a valid manifest (repo present for revision_from).
	env := &registry.Env{Project: "globex", Env: "prod", Services: []*registry.Service{web}}
	if err := env.Validate(); err != nil {
		t.Errorf("render app with source invalid: %v", err)
	}

	// A git-linked render service with no repo reported gets no source (would be
	// invalid), and managed DBs never get one.
	noRepo := serviceFromResource(providers.Resource{Provider: "render", ID: "srv-x", Name: "globex-prod-api", Kind: "web"}, "api")
	if noRepo.Source != nil {
		t.Errorf("render service without repo should have no source, got %+v", noRepo.Source)
	}
	db := serviceFromResource(providers.Resource{Provider: "render", ID: "srv-2", Name: "globex-prod-db", Kind: "postgres", Repo: "x"}, "db")
	if db.Source != nil {
		t.Errorf("render postgres should have no source, got %+v", db.Source)
	}
	hz := serviceFromResource(providers.Resource{Provider: "hetzner", ID: "9", Name: "globex-prod-web", Kind: "server", IPv4: "203.0.113.41"}, "web")
	if hz.Source != nil {
		t.Errorf("hetzner source should be nil (no api revision reader), got %+v", hz.Source)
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
