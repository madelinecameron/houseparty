package mcp

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/secrets"
)

const (
	classRead = "[read] "
	classPlan = "[plan] "
	classAct  = "[act] "
)

func (s *Server) authorizeTool(name string) error {
	p := s.Permissions
	switch name {
	case "houseparty_ls", "houseparty_find", "houseparty_join", "houseparty_deploy",
		"houseparty_provenance", "houseparty_previews", "houseparty_reap":
		return nil
	case "houseparty_register":
		if p.RegistryWrites {
			return nil
		}
		return fmt.Errorf("%s requires --allow-registry-writes", name)
	case "houseparty_dev_run":
		if p.LocalExec {
			return nil
		}
		return fmt.Errorf("%s requires --allow-local-exec", name)
	case "houseparty_dev_list", "houseparty_dev_check":
		if p.WorktreeReads {
			return nil
		}
		return fmt.Errorf("%s requires --allow-worktree-reads", name)
	case "houseparty_status", "houseparty_cost":
		if p.LiveInventory {
			return nil
		}
		return fmt.Errorf("%s requires --allow-live-inventory", name)
	default:
		return fmt.Errorf("unknown tool %q", name)
	}
}

// toolDefs lists the tools this server can dispatch and their JSON schemas.
func (s *Server) toolDefs() []map[string]any {
	defs := append(registryToolDefs(), devToolDefs()...)
	enabled := make([]map[string]any, 0, len(defs))
	for _, def := range defs {
		name, _ := def["name"].(string)
		if s.authorizeTool(name) != nil {
			continue
		}
		description, _ := def["description"].(string)
		def["annotations"] = map[string]any{
			"readOnlyHint": strings.HasPrefix(description, classRead) || strings.HasPrefix(description, classPlan),
		}
		enabled = append(enabled, def)
	}
	return enabled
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
			"description": classRead + "Look up an environment or service, including service names, roles, hosts, connection methods and lifecycle status. Project/env/service may be unambiguous prefixes.",
			"inputSchema": obj(props{"project": str, "env": str, "service": str}, []string{"project", "env"}),
		},
		{
			"name":        "houseparty_status",
			"description": classRead + "Reconcile the registry against live Tailscale nodes and provider inventory; report drift, plus an observation per machine, service and scheduled job (lifecycle, source, observed_at, freshness, availability) and check_gaps for what could not be read. Queries live APIs but changes nothing. Omit args for a full sweep.",
			"inputSchema": obj(props{"project": str, "env": str}, nil),
		},
		{
			"name":        "houseparty_register",
			"description": classAct + "Add a new service to the registry and review the Git diff. To change an existing service, edit and review its YAML directly. Store secrets as pointers (" + strings.Join(secrets.Schemes(), ", ") + "), never raw values.",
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
			"description": classPlan + "Plan a connection using exact project, environment and service names. Omit service to use an unambiguous primary service. Secret values are redacted.",
			"inputSchema": actionPlanSchema(false),
		},
		{
			"name":        "houseparty_deploy",
			"description": classPlan + "Plan a deployment using exact project, environment and service names. Set all=true without a service name to plan every deployable service in the environment.",
			"inputSchema": actionPlanSchema(true),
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
			"name":        "houseparty_previews",
			"description": classRead + "List declared preview expiry and automatic reaping policy. Optionally return expired previews only.",
			"inputSchema": obj(props{"expired": map[string]any{"type": "boolean"}}, nil),
		},
		{
			"name":        "houseparty_reap",
			"description": classPlan + "List expired previews selected for cleanup. Bulk mode selects only previews with auto_reap enabled. No commands are returned or run.",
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

func actionPlanSchema(bulk bool) map[string]any {
	name := map[string]any{"type": "string", "minLength": 1}
	properties := props{"project": name, "env": name, "service": name}
	if bulk {
		properties["all"] = map[string]any{"type": "boolean"}
	}
	schema := obj(properties, []string{"project", "env"})
	schema["additionalProperties"] = false
	return schema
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

	result, err := registry.AddServices(s.Cfg.RegistryPath, a.Project, a.Env, svc)
	if err != nil {
		return "", fmt.Errorf("cannot register service. Check the registry locally with houseparty validate")
	}
	if len(result.Existing) != 0 {
		return "", fmt.Errorf("service %q already exists. Edit and review %s directly", svc.Name, result.Path)
	}
	verb := "updated"
	if result.Created {
		verb = "created"
	}
	return jsonString(map[string]any{
		"result":   verb,
		"manifest": result.Path,
		"ref":      registry.Ref{Project: a.Project, Env: a.Env, Service: a.Service}.String(),
	})
}
