package mcp

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/secrets"
	"gopkg.in/yaml.v3"
)

// Tool naming and classification
//
// Every tool is named houseparty_<family>_<operation>, and every description
// opens with one of three class markers so an agent can tell what a call will
// do before it makes it:
//
//	[read]  observes; changes nothing, anywhere.
//	[plan]  returns a command for the caller to run; changes nothing itself.
//	[act]   changes something — a manifest, a running process, a stored file.
//
// The marker is the contract, not the name: an earlier catalog encoded it in
// suffixes (_command, _plan) on two tools and nowhere else, which meant the
// other seven had to be guessed at.
//
// A verb enum appears only where the operations are genuinely the same call
// with a different string (houseparty_dev_run). Operations with different
// arguments get their own tool.
const (
	classRead = "[read] "
	classPlan = "[plan] "
	classAct  = "[act] "
)

// toolDefs returns the MCP tool catalog with JSON Schemas.
func toolDefs() []map[string]any {
	defs := append(registryToolDefs(), devToolDefs()...)
	for _, def := range defs {
		description, _ := def["description"].(string)
		def["annotations"] = map[string]any{
			"readOnlyHint": strings.HasPrefix(description, classRead) || strings.HasPrefix(description, classPlan),
		}
	}
	return defs
}

func registryToolDefs() []map[string]any {
	str := map[string]any{"type": "string"}
	return []map[string]any{
		{
			"name":        "houseparty_ls",
			"description": classRead + "List projects, environments, and services in the registry. Optionally filter by project.",
			"inputSchema": obj(props{"project": str}, nil),
		},
		{
			"name":        "houseparty_find",
			"description": classRead + "Get full details for an environment, or a single service, including hosts, connect method, deploy config, and secret pointers (never secret values). Project/env/service may be unambiguous prefixes.",
			"inputSchema": obj(props{"project": str, "env": str, "service": str}, []string{"project", "env"}),
		},
		{
			"name":        "houseparty_status",
			"description": classRead + "Reconcile the registry against live Tailscale nodes and provider inventory; report drift, plus an observation per machine, service and scheduled job (lifecycle, source, observed_at, freshness, availability) and check_gaps for what could not be read. Queries live APIs but changes nothing. Omit args for a full sweep.",
			"inputSchema": obj(props{"project": str, "env": str}, nil),
		},
		{
			"name":        "houseparty_register",
			"description": classAct + "Add or update a service in the registry. Writes a manifest file — a reviewable git change, and the only tool here that touches the registry. Store secrets as pointers (" + strings.Join(secrets.Schemes(), ", ") + "), never raw values.",
			"inputSchema": obj(props{
				"project":     str,
				"env":         str,
				"service":     str,
				"role":        enumStr("app", "worker", "postgres", "redis", "proxy", "cron", "machine", "other"),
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
			"name":        "houseparty_join",
			"description": classPlan + "Return the exact command to connect to a service (tailscale ssh / render ssh / psql / redis-cli), with any secret redacted. Does NOT connect — the caller runs it. Omit service to target the env's primary box.",
			"inputSchema": obj(props{"project": str, "env": str, "service": str}, []string{"project", "env"}),
		},
		{
			"name":        "houseparty_deploy",
			"description": classPlan + "Return the deploy command(s) for a service or an entire env. Does NOT deploy — the caller runs it. Omit service to plan every deployable service.",
			"inputSchema": obj(props{"project": str, "env": str, "service": str}, []string{"project", "env"}),
		},
		{
			"name":        "houseparty_cost",
			"description": classRead + "Estimate monthly spend by correlating the registry against live provider inventory, and flag orphans (billable resources in no manifest — the same set `houseparty_status` reports as untracked). Estimates use provider-stated prices or an embedded price book; unpriced resources are listed, never counted as zero. Omit args for the whole registry.",
			"inputSchema": obj(props{"project": str, "env": str}, nil),
		},
		{
			"name":        "houseparty_provenance",
			"description": classPlan + "Return how a service's running revision would be read (kamal/render-api/file/image-label) and where its source lives. Does NOT read the deployed revision and never shells into a box, so it reports no drift; run the `houseparty provenance` CLI for an executed comparison. Omit service to plan every service with a source.",
			"inputSchema": obj(props{"project": str, "env": str, "service": str}, []string{"project", "env"}),
		},
		{
			"name":        "houseparty_fleet",
			"description": classRead + "Reconcile the workplace toolchain contract (which tools/versions every machine should carry) against what each machine reports installed via poppy. Reports per-machine drift: behind, missing, ahead, or unmanaged tools. Requires workplace-protocols.yaml; the installed side needs poppy on PATH. Takes no arguments.",
			"inputSchema": obj(props{}, nil),
		},
		{
			"name":        "houseparty_previews",
			"description": classRead + "List declared preview expiry and automatic reaping policy. Optionally return expired previews only.",
			"inputSchema": obj(props{"expired": map[string]any{"type": "boolean"}}, nil),
		},
		{
			"name":        "houseparty_reap",
			"description": classPlan + "Return exact commands for expired preview cleanup. A named preview may be manual; bulk mode returns only previews with auto_reap enabled. Does NOT execute them.",
			"inputSchema": obj(props{"project": str, "env": str, "expired": map[string]any{"type": "boolean"}}, nil),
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
