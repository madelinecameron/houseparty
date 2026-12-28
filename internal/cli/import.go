package cli

import (
	"fmt"
	"path/filepath"
	"strings"

	"github.com/madelinecameron/houseparty/internal/providers"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/ui"
)

var cmdImport = &Command{
	Name:  "import",
	Args:  "[provider] [--apply]",
	Short: "Adopt live provider resources into the registry as service manifests",
	Long: `Enumerate resources from every provider whose token is set (or just the
named one) and turn each into a service manifest. A resource is bucketed into a
project/env by its name using the convention <project>-<env>-<service>, where
the environment segment marks where the project name ends:

  acme-prod-web              -> acme / prod / web
  example-acme-prod-api    -> example-acme / prod / api
  acme-prod-web-worker       -> acme / prod / web-worker

Both the project and the service may contain dashes; the environment may not.
Recognized environments default to dev, staging, prod and internal — set
'environments:' in the config to change that. A name with no environment
segment is skipped and reported rather than guessed at. Kind maps to role
(server→app, postgres→postgres, redis→redis, worker→worker, …).

Dry-run by default: it prints what it would create and writes nothing. Re-run
with --apply to write the manifests.

  houseparty import                 # plan an import from all detected providers
  houseparty import hetzner         # scope to one provider
  houseparty import --apply         # write the manifests
  houseparty import --json          # machine-readable plan

Providers come from tokens in the environment (HETZNER_TOKEN, VULTR_API_KEY,
RENDER_API_KEY), a Clawband gateway (CLAWBAND_URL + CLAWBAND_TOKEN), or the aws
CLI (HOUSEPARTY_AWS_PROFILES + HOUSEPARTY_AWS_REGIONS). A provider that is not
configured is skipped and noted.`,
	Run: runImport,
}

// plannedService is one enumerated resource resolved to its registry
// destination. Applied is set true once it has actually been written.
type plannedService struct {
	Provider string `json:"provider"`
	Resource string `json:"resource"`
	Project  string `json:"project"`
	Env      string `json:"env"`
	Service  string `json:"service"`
	Role     string `json:"role"`
	Applied  bool   `json:"applied"`
}

type skippedResource struct {
	Provider string `json:"provider"`
	Resource string `json:"resource"`
	Reason   string `json:"reason"`
}

type importPlan struct {
	Imported  []plannedService  `json:"imported"`
	Skipped   []skippedResource `json:"skipped"`
	Unchecked []string          `json:"unchecked,omitempty"`
}

// importEnvKey buckets services by their destination env manifest.
type importEnvKey struct{ project, env string }

func runImport(ctx *Context, args []string) error {
	apply := popFlag(&args, "--apply")
	force := popFlag(&args, "--force")

	active, skipped := providers.Detected()
	if len(args) > 0 {
		only := strings.ToLower(args[0])
		active = filterProviders(active, only)
		if len(active) == 0 {
			return fmt.Errorf("provider %q is not configured (want hetzner|vultr|render|aws)", args[0])
		}
	}
	if len(active) == 0 {
		return fmt.Errorf("no providers configured — set HETZNER_TOKEN, VULTR_API_KEY or RENDER_API_KEY, a CLAWBAND_TOKEN, or HOUSEPARTY_AWS_PROFILES")
	}

	res, errs := providers.GatherAll(active)
	for _, e := range errs {
		fmt.Fprintln(ctx.Err, ui.Warn(e.Error()))
	}

	plan := importPlan{Unchecked: skipped}

	// Group services by destination env so each manifest is written once.
	byEnv := map[importEnvKey][]*registry.Service{}
	var order []importEnvKey

	envNames := ctx.Cfg.Envs()
	for _, r := range res {
		project, env, service, ok := parseResourceName(r.Name, envNames)
		if !ok {
			plan.Skipped = append(plan.Skipped, skippedResource{
				Provider: r.Provider, Resource: r.Name,
				Reason: "no environment segment (" + strings.Join(envNames, "/") + ") in the name",
			})
			continue
		}
		svc := serviceFromResource(r, service)
		plan.Imported = append(plan.Imported, plannedService{
			Provider: r.Provider, Resource: r.Name,
			Project: project, Env: env, Service: service, Role: string(svc.Role),
		})
		k := importEnvKey{project, env}
		if _, seen := byEnv[k]; !seen {
			order = append(order, k)
		}
		byEnv[k] = append(byEnv[k], svc)
	}

	if apply {
		written := writeManifests(ctx, order, byEnv, force)
		for i := range plan.Imported {
			p := &plan.Imported[i]
			p.Applied = written[p.Project+"/"+p.Env+"/"+p.Service]
		}
	}

	if ctx.JSON {
		return ctx.writeJSON(plan)
	}
	printImport(ctx, plan, apply)
	return nil
}

// writeManifests writes each env's manifest, upserting its services. It returns
// the set of "project/env/service" keys actually written, so the plan can mark
// them. A pre-existing service is skipped unless force; an env that fails to
// validate is left untouched (none of its services count as written).
func writeManifests(ctx *Context, order []importEnvKey, byEnv map[importEnvKey][]*registry.Service, force bool) map[string]bool {
	written := map[string]bool{}
	for _, k := range order {
		path := filepath.Join(ctx.Cfg.RegistryPath, k.project, k.env+".yaml")
		e, _, err := loadOrNewEnv(path, k.project, k.env)
		if err != nil {
			fmt.Fprintln(ctx.Err, ui.Warn(fmt.Sprintf("%s/%s: %v", k.project, k.env, err)))
			continue
		}
		var staged []string
		for _, svc := range byEnv[k] {
			if existing := e.Find(svc.Name); existing != nil && !force {
				fmt.Fprintln(ctx.Err, ui.Warn(fmt.Sprintf("%s/%s/%s exists — skipping (use --force to overwrite)", k.project, k.env, svc.Name)))
				continue
			}
			upsertService(e, svc)
			staged = append(staged, svc.Name)
		}
		if len(staged) == 0 {
			continue
		}
		if err := e.Validate(); err != nil {
			fmt.Fprintln(ctx.Err, ui.Warn(fmt.Sprintf("%s/%s invalid, not written: %v", k.project, k.env, err)))
			continue
		}
		if err := writeEnv(path, e); err != nil {
			fmt.Fprintln(ctx.Err, ui.Warn(fmt.Sprintf("%s/%s: %v", k.project, k.env, err)))
			continue
		}
		for _, name := range staged {
			written[k.project+"/"+k.env+"/"+name] = true
		}
	}
	return written
}

// parseResourceName splits a provider resource name into project/env/service by
// the <project>-<env>-<service> convention, where the environment segment is
// what marks the boundary. Both project and service may contain dashes:
// "example-acme-prod-service" is project "example-acme", env "prod",
// service "service".
//
// Taking project and env as simply the first two segments — as this did — meant
// a hyphenated project could not be expressed at all, and worse, that anything
// with three segments parsed as *something*. "dev-spec-house" silently became
// project "dev", env "spec", and would have been written to the registry under
// a project that does not exist. Requiring a known environment means a name
// that does not follow the convention is now reported as skipped instead of
// being invented.
//
// The scan starts at the second segment so the project is never empty, and the
// first environment match wins, so a service may itself be called "dev". The
// last segment is never considered, since a service name is required.
func parseResourceName(name string, envs []string) (project, env, service string, ok bool) {
	parts := strings.Split(name, "-")
	if len(parts) < 3 {
		return "", "", "", false
	}
	known := make(map[string]bool, len(envs))
	for _, e := range envs {
		known[strings.ToLower(e)] = true
	}
	for i := 1; i < len(parts)-1; i++ {
		if !known[strings.ToLower(parts[i])] {
			continue
		}
		// A leading dash would leave the project empty, e.g. "-prod-web".
		if project = strings.Join(parts[:i], "-"); project == "" {
			return "", "", "", false
		}
		return project, parts[i], strings.Join(parts[i+1:], "-"), true
	}
	return "", "", "", false
}

// serviceFromResource builds a registry service from a resource, choosing a
// connect method that keeps the manifest valid: managed databases use the
// provider API, render services use render-ssh (which needs no host), and
// everything else uses tailscale-ssh with the resource's name/IP as host.
func serviceFromResource(r providers.Resource, service string) *registry.Service {
	role := kindToRole(r.Kind)
	host := r.Name
	if host == "" {
		host = r.IPv4
	}
	svc := &registry.Service{
		Name:       service,
		Role:       role,
		Provider:   r.Provider,
		ProviderID: r.ID,
		Host:       host,
	}
	switch {
	case r.Provider == "render":
		svc.Connect = registry.ConnectRenderSSH
		// Render exposes both the connected git repo and the deployed commit via
		// its API — so provenance can read the running revision AND compare it to
		// the repo tip out of the box. Only git-linked services carry a repo;
		// managed Postgres, image-only services and bare machines don't, and get
		// no source — a box that deploys nothing has no revision to read.
		if r.Repo != "" && !hasNoDeployedRevision(role) {
			svc.Source = &registry.Source{
				Repo:         r.Repo,
				Branch:       r.Branch,
				RevisionFrom: registry.RevisionFromRenderAPI,
			}
		}
	case role == registry.RolePostgres || role == registry.RoleRedis:
		svc.Connect = registry.ConnectProviderAPI
	default:
		svc.Connect = registry.ConnectTailscaleSSH
	}
	return svc
}

// hasNoDeployedRevision reports whether a role is one that never runs deployed
// code, and so should never be given a source block for provenance to read.
func hasNoDeployedRevision(role registry.Role) bool {
	switch role {
	case registry.RolePostgres, registry.RoleRedis, registry.RoleMachine:
		return true
	}
	return false
}

// kindToRole maps a provider's resource kind to a role.
//
// Note that no kind maps to RoleMachine: providers report a development VM and
// an application server both as "server", so nothing here can tell them apart.
// Rather than guess from the environment segment — dev environments do host
// real services — import labels these "app" and leaves the correction to the
// operator, which the dry-run plan shows before anything is written.
func kindToRole(kind string) registry.Role {
	switch strings.ToLower(kind) {
	case "server", "instance", "web", "app":
		return registry.RoleApp
	case "worker":
		return registry.RoleWorker
	case "postgres", "postgresql", "database", "db":
		return registry.RolePostgres
	case "redis", "keyvalue", "cache":
		return registry.RoleRedis
	case "proxy", "loadbalancer", "lb":
		return registry.RoleProxy
	case "cron":
		return registry.RoleCron
	default:
		return registry.RoleOther
	}
}

func filterProviders(active []providers.Provider, only string) []providers.Provider {
	var out []providers.Provider
	for _, p := range active {
		if strings.ToLower(p.Name()) == only {
			out = append(out, p)
		}
	}
	return out
}

func printImport(ctx *Context, plan importPlan, applied bool) {
	w := ctx.Out
	for _, u := range plan.Unchecked {
		fmt.Fprintln(w, ui.Dim("skipped provider: "+u))
	}
	if len(plan.Imported) == 0 && len(plan.Skipped) == 0 {
		fmt.Fprintln(w, ui.Dim("no resources found at the detected providers"))
		return
	}

	if len(plan.Imported) > 0 {
		verb := "would import"
		if applied {
			verb = "imported"
		}
		fmt.Fprintf(w, ui.Bold("%s %d resource(s):\n"), verb, len(plan.Imported))
		headers := []string{"PROVIDER", "RESOURCE", "DESTINATION", "ROLE"}
		if applied {
			headers = append(headers, "STATUS")
		}
		t := ui.NewTable(headers...)
		for _, p := range plan.Imported {
			dest := p.Project + "/" + p.Env + "/" + p.Service
			row := []string{p.Provider, p.Resource, dest, p.Role}
			if applied {
				if p.Applied {
					row = append(row, ui.OK("written"))
				} else {
					row = append(row, ui.Dim("skipped"))
				}
			}
			t.Row(row...)
		}
		t.Render(w)
		fmt.Fprintln(w)
	}

	if len(plan.Skipped) > 0 {
		fmt.Fprintf(w, ui.Dim("skipped %d (no <project>-<env>-<service> environment segment):\n"), len(plan.Skipped))
		for _, s := range plan.Skipped {
			fmt.Fprintf(w, ui.Dim("  %s  %s\n"), s.Provider, s.Resource)
		}
		fmt.Fprintln(w)
	}

	if !applied && len(plan.Imported) > 0 {
		fmt.Fprintln(w, ui.Dim("(dry-run — re-run with --apply to write)"))
	}
}
