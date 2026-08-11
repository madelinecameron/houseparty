package mcp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
	"houseparty/internal/registry"
)

// toolDefs returns the MCP tool catalog with JSON Schemas.
func toolDefs() []map[string]any {
	return append(registryToolDefs(), devToolDefs()...)
}

func registryToolDefs() []map[string]any {
	str := map[string]any{"type": "string"}
	return []map[string]any{
		{
			"name":        "houseparty_ls",
			"description": "List projects, environments, and services in the registry. Optionally filter by project.",
			"inputSchema": obj(props{"project": str}, nil),
		},
		{
			"name":        "houseparty_find",
			"description": "Get full details for an environment, or a single service, including hosts, connect method, deploy config, and secret pointers (never secret values). Project/env/service may be unambiguous prefixes.",
			"inputSchema": obj(props{"project": str, "env": str, "service": str}, []string{"project", "env"}),
		},
		{
			"name":        "houseparty_status",
			"description": "Reconcile the registry against live Tailscale nodes and provider inventory; report drift. Read-only. Omit args for a full sweep.",
			"inputSchema": obj(props{"project": str, "env": str}, nil),
		},
		{
			"name":        "houseparty_register",
			"description": "Add or update a service in the registry (writes a manifest file — a reviewable change). Store secrets as pointers (op://, render-env://, env://), never raw values.",
			"inputSchema": obj(props{
				"project":     str,
				"env":         str,
				"service":     str,
				"role":        enumStr("app", "worker", "postgres", "redis", "proxy", "cron", "other"),
				"provider":    str,
				"connect":     enumStr("tailscale-ssh", "ssh", "render-ssh", "provider-api"),
				"host":        str,
				"port":        map[string]any{"type": "integer"},
				"provider_id": str,
				"conn_secret": str,
				"tags":        map[string]any{"type": "array", "items": str},
			}, []string{"project", "env", "service", "connect"}),
		},
		{
			"name":        "houseparty_join_command",
			"description": "Return the exact command to connect to a service (tailscale ssh / render ssh / psql / redis-cli), with any secret redacted. Does NOT execute — the caller runs it. Omit service to target the env's primary box.",
			"inputSchema": obj(props{"project": str, "env": str, "service": str}, []string{"project", "env"}),
		},
		{
			"name":        "houseparty_deploy_plan",
			"description": "Return the deploy command(s) for a service or an entire env, without executing. Omit service to plan every deployable service.",
			"inputSchema": obj(props{"project": str, "env": str, "service": str}, []string{"project", "env"}),
		},
		{
			"name":        "houseparty_cost",
			"description": "Estimate monthly spend by correlating the registry against live provider inventory, and flag orphans (billable resources in no manifest). Read-only. Estimates use provider-stated prices or an embedded price book; unpriced resources are listed, never counted as zero. Omit args for the whole registry.",
			"inputSchema": obj(props{"project": str, "env": str}, nil),
		},
		{
			"name":        "houseparty_provenance",
			"description": "Return the provenance plan for a service or env: its source repo/branch and how the running revision would be read (kamal/render-api/file/image-label). Conservative — like join/deploy it returns the plan, NOT an executed comparison, and never shells into a box. Run `houseparty provenance` to read the deployed revision and see drift. Omit service to plan every service with a source.",
			"inputSchema": obj(props{"project": str, "env": str, "service": str}, []string{"project", "env"}),
		},
		{
			"name":        "houseparty_fleet",
			"description": "Reconcile the fabric toolchain contract (which tools/versions every machine should carry) against what each machine reports installed via poppy. Read-only. Reports per-machine drift: behind, missing, ahead, or unmanaged tools. Requires a fabric.yaml; the installed side needs poppy on PATH. Takes no arguments.",
			"inputSchema": obj(props{}, nil),
		},
	}
}

type props = map[string]any

func obj(properties props, required []string) map[string]any {
	m := map[string]any{"type": "object", "properties": properties}
	if len(required) > 0 {
		m["required"] = required
	}
	return m
}

func enumStr(vals ...string) map[string]any {
	return map[string]any{"type": "string", "enum": vals}
}

func (s *Server) toolRegister(raw json.RawMessage) (string, error) {
	var a struct {
		Project    string   `json:"project"`
		Env        string   `json:"env"`
		Service    string   `json:"service"`
		Role       string   `json:"role"`
		Provider   string   `json:"provider"`
		Connect    string   `json:"connect"`
		Host       string   `json:"host"`
		Port       int      `json:"port"`
		ProviderID string   `json:"provider_id"`
		ConnSecret string   `json:"conn_secret"`
		Tags       []string `json:"tags"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", err
	}
	if a.Project == "" || a.Env == "" || a.Service == "" || a.Connect == "" {
		return "", fmt.Errorf("project, env, service, and connect are required")
	}
	if a.Role == "" {
		a.Role = "app"
	}
	svc := &registry.Service{
		Name:             a.Service,
		Role:             registry.Role(a.Role),
		Provider:         a.Provider,
		Connect:          registry.ConnectMethod(a.Connect),
		Host:             a.Host,
		Port:             a.Port,
		ProviderID:       a.ProviderID,
		ConnectionSecret: a.ConnSecret,
		Tags:             a.Tags,
	}

	path := filepath.Join(s.Cfg.RegistryPath, a.Project, a.Env+".yaml")
	e, existed, err := loadEnvFile(path, a.Project, a.Env)
	if err != nil {
		return "", err
	}
	replaced := e.Find(svc.Name) != nil
	upsert(e, svc)
	if err := e.Validate(); err != nil {
		return "", fmt.Errorf("resulting manifest invalid: %w", err)
	}
	if err := writeEnvFile(path, e); err != nil {
		return "", err
	}
	verb := "created"
	if existed {
		verb = "updated"
	}
	if replaced {
		verb = "replaced service in"
	}
	return jsonString(map[string]any{
		"result":   verb,
		"manifest": path,
		"ref":      registry.Ref{Project: a.Project, Env: a.Env, Service: a.Service}.String(),
	})
}

// The manifest read/write helpers here mirror the cli package but are kept
// local so the mcp package has no dependency on cli.

func loadEnvFile(path, project, env string) (*registry.Env, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &registry.Env{Project: project, Env: env}, false, nil
		}
		return nil, false, err
	}
	var e registry.Env
	if err := yaml.Unmarshal(data, &e); err != nil {
		return nil, false, err
	}
	if e.Project == "" {
		e.Project = project
	}
	if e.Env == "" {
		e.Env = env
	}
	return &e, true, nil
}

func upsert(e *registry.Env, svc *registry.Service) {
	for i, s := range e.Services {
		if s.Name == svc.Name {
			e.Services[i] = svc
			return
		}
	}
	e.Services = append(e.Services, svc)
}

func writeEnvFile(path string, e *registry.Env) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	e.SourceFile = ""
	data, err := yaml.Marshal(e)
	if err != nil {
		return err
	}
	header := "# Managed by houseparty. Secrets are pointers, never values.\n"
	return os.WriteFile(path, append([]byte(header), data...), 0o644)
}
