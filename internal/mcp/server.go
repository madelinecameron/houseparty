// Package mcp exposes typed infrastructure tools over JSON-RPC on stdio.
// The default server provides offline registry discovery and planning.
package mcp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/connect"
	"github.com/madelinecameron/houseparty/internal/cost"
	"github.com/madelinecameron/houseparty/internal/deploy"
	"github.com/madelinecameron/houseparty/internal/livestatus"
	"github.com/madelinecameron/houseparty/internal/metrics"
	"github.com/madelinecameron/houseparty/internal/preview"
	"github.com/madelinecameron/houseparty/internal/provenance"
	"github.com/madelinecameron/houseparty/internal/providers"
	"github.com/madelinecameron/houseparty/internal/reconcile"
	"github.com/madelinecameron/houseparty/internal/registry"
)

const protocolVersion = "2024-11-05"

// Server holds the config used to answer tool calls.
type Server struct {
	Cfg         *config.Config
	Permissions Permissions
	Version     string
	Now         func() time.Time
}

// Permissions enables optional capabilities for one server process.
type Permissions struct {
	RegistryWrites bool
	LocalExec      bool
	LiveInventory  bool
	WorktreeReads  bool
}

// Serve runs the JSON-RPC loop until stdin closes.
func (s *Server) Serve(in io.Reader, out io.Writer) error {
	sc := bufio.NewScanner(in)
	sc.Buffer(make([]byte, 0, 64*1024), 8*1024*1024)
	enc := json.NewEncoder(out)

	for sc.Scan() {
		line := sc.Bytes()
		if len(line) == 0 {
			continue
		}
		var req rpcRequest
		if err := json.Unmarshal(line, &req); err != nil {
			_ = enc.Encode(errorResponse(nil, -32700, "parse error: "+err.Error()))
			continue
		}
		resp, isNotification := s.handle(&req)
		if isNotification {
			continue
		}
		if err := enc.Encode(resp); err != nil {
			return err
		}
	}
	return sc.Err()
}

type rpcRequest struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Method  string          `json:"method"`
	Params  json.RawMessage `json:"params"`
}

type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Result  any             `json:"result,omitempty"`
	Error   *rpcError       `json:"error,omitempty"`
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}

func (s *Server) handle(req *rpcRequest) (*rpcResponse, bool) {
	switch req.Method {
	case "initialize":
		return ok(req.ID, map[string]any{
			"protocolVersion": protocolVersion,
			"capabilities":    map[string]any{"tools": map[string]any{}},
			"serverInfo":      map[string]any{"name": "houseparty", "version": s.Version},
		}), false
	case "notifications/initialized", "notifications/cancelled":
		return nil, true
	case "ping":
		return ok(req.ID, map[string]any{}), false
	case "tools/list":
		return ok(req.ID, map[string]any{"tools": s.toolDefs()}), false
	case "tools/call":
		return s.callTool(req), false
	default:
		return errorResponse(req.ID, -32601, "method not found: "+req.Method), false
	}
}

func (s *Server) callTool(req *rpcRequest) *rpcResponse {
	var p struct {
		Name      string          `json:"name"`
		Arguments json.RawMessage `json:"arguments"`
	}
	if err := json.Unmarshal(req.Params, &p); err != nil {
		return errorResponse(req.ID, -32602, "invalid params: "+err.Error())
	}
	result, err := s.dispatch(p.Name, p.Arguments)
	if err != nil {
		// Tool errors are reported in-band (isError) so the agent can react.
		return ok(req.ID, toolResult(err.Error(), true))
	}
	return ok(req.ID, toolResult(result, false))
}

// dispatch runs a tool and returns its textual result (usually JSON).
func (s *Server) dispatch(name string, rawArgs json.RawMessage) (string, error) {
	if err := s.authorizeTool(name); err != nil {
		return "", err
	}
	switch name {
	case "houseparty_ls":
		return s.toolLs(rawArgs)
	case "houseparty_find":
		return s.toolFind(rawArgs)
	case "houseparty_status":
		return s.toolStatus(rawArgs)
	case "houseparty_register":
		return s.toolRegister(rawArgs)
	case "houseparty_join":
		return s.toolJoinCommand(rawArgs)
	case "houseparty_deploy":
		return s.toolDeployPlan(rawArgs)
	case "houseparty_cost":
		return s.toolCost(rawArgs)
	case "houseparty_provenance":
		return s.toolProvenance(rawArgs)
	case "houseparty_previews":
		return s.toolPreviews(rawArgs)
	case "houseparty_reap":
		return s.toolReap(rawArgs)
	}
	if out, handled, err := s.dispatchDev(name, rawArgs); handled {
		return out, err
	}
	return "", fmt.Errorf("unknown tool %q", name)
}

func (s *Server) now() time.Time {
	if s.Now != nil {
		return s.Now()
	}
	return time.Now()
}

func (s *Server) loadRegistry() (*registry.Registry, error) {
	reg, err := registry.Load(s.Cfg.RegistryPath)
	if err != nil {
		return nil, fmt.Errorf("cannot load a valid registry; check it locally with houseparty validate")
	}
	return reg, nil
}

func jsonString(v any) (string, error) {
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false) // keep <, >, & literal for readable agent output
	enc.SetIndent("", "  ")
	if err := enc.Encode(v); err != nil {
		return "", err
	}
	return strings.TrimRight(buf.String(), "\n"), nil
}

// --- tool implementations ---

type catalogService struct {
	Name     string                 `json:"name"`
	Role     registry.Role          `json:"role"`
	Provider string                 `json:"provider,omitempty"`
	Connect  registry.ConnectMethod `json:"connect"`
	Host     string                 `json:"host,omitempty"`
	Port     int                    `json:"port,omitempty"`
	Machine  string                 `json:"machine,omitempty"`
	Status   registry.Status        `json:"status"`
}

func serviceDetails(s *registry.Service) catalogService {
	return catalogService{
		Name: s.Name, Role: s.Role, Provider: s.Provider, Connect: s.Connect,
		Host: s.Host, Port: s.Port, Machine: s.Machine, Status: s.StatusOrDefault(),
	}
}

type catalogEnv struct {
	Project  string           `json:"project"`
	Env      string           `json:"env"`
	Region   string           `json:"region,omitempty"`
	Services []catalogService `json:"services"`
}

func envDetails(e *registry.Env) catalogEnv {
	result := catalogEnv{Project: e.Project, Env: e.Env, Region: e.Region, Services: make([]catalogService, 0, len(e.Services))}
	for _, svc := range e.Services {
		result.Services = append(result.Services, serviceDetails(svc))
	}
	return result
}

func (s *Server) toolLs(raw json.RawMessage) (string, error) {
	var args struct {
		Project string `json:"project"`
	}
	_ = json.Unmarshal(raw, &args)
	reg, err := s.loadRegistry()
	if err != nil {
		return "", err
	}
	envs := reg.Envs
	if args.Project != "" {
		envs = reg.EnvsOf(args.Project)
	}
	catalog := make([]catalogEnv, 0, len(envs))
	for _, env := range envs {
		catalog = append(catalog, envDetails(env))
	}
	return jsonString(catalog)
}

func (s *Server) toolFind(raw json.RawMessage) (string, error) {
	var args struct {
		Project string `json:"project"`
		Env     string `json:"env"`
		Service string `json:"service"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", err
	}
	reg, err := s.loadRegistry()
	if err != nil {
		return "", err
	}
	m, err := reg.Resolve(args.Project, args.Env, args.Service)
	if err != nil {
		return "", err
	}
	if m.Service != nil {
		return jsonString(serviceDetails(m.Service))
	}
	return jsonString(envDetails(m.Env))
}

func (s *Server) toolStatus(raw json.RawMessage) (string, error) {
	var args struct {
		Project string `json:"project"`
		Env     string `json:"env"`
	}
	_ = json.Unmarshal(raw, &args)
	reg, err := s.loadRegistry()
	if err != nil {
		return "", err
	}
	var envs []*registry.Env
	switch {
	case args.Project != "" && args.Env != "":
		m, err := reg.Resolve(args.Project, args.Env, "")
		if err != nil {
			return "", err
		}
		envs = []*registry.Env{m.Env}
	case args.Project != "":
		envs = reg.EnvsOf(args.Project)
	default:
		envs = reg.Envs
	}

	base, _ := metrics.URL(func() (string, error) { return reg.ServiceURL("metrics") })
	in := livestatus.Gather(context.Background(), base, func(string) {})
	return jsonString(reconcile.Run(envs, registry.Own(reg.Envs), in))
}

func (s *Server) toolCost(raw json.RawMessage) (string, error) {
	var args struct {
		Project string `json:"project"`
		Env     string `json:"env"`
	}
	_ = json.Unmarshal(raw, &args)
	reg, err := s.loadRegistry()
	if err != nil {
		return "", err
	}
	var envs []*registry.Env
	switch {
	case args.Project != "" && args.Env != "":
		m, err := reg.Resolve(args.Project, args.Env, "")
		if err != nil {
			return "", err
		}
		envs = []*registry.Env{m.Env}
	case args.Project != "":
		envs = reg.EnvsOf(args.Project)
	default:
		envs = reg.Envs
	}

	book, err := cost.DefaultBook()
	if err != nil {
		return "", err
	}
	active, skipped := providers.Detected()
	var res []providers.Resource
	if len(active) > 0 {
		res, _ = providers.GatherAll(active)
	}
	rep := cost.Estimate(envs, registry.Own(reg.Envs), res, book)
	rep.Unchecked = skipped
	return jsonString(rep)
}

func (s *Server) toolProvenance(raw json.RawMessage) (string, error) {
	var args struct {
		Project string `json:"project"`
		Env     string `json:"env"`
		Service string `json:"service"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", err
	}
	reg, err := s.loadRegistry()
	if err != nil {
		return "", err
	}
	m, err := reg.Resolve(args.Project, args.Env, args.Service)
	if err != nil {
		return "", err
	}
	var svcs []*registry.Service
	if m.Service != nil {
		svcs = []*registry.Service{m.Service}
	} else {
		svcs = m.Env.Services
	}

	var plans []map[string]any
	for _, sv := range svcs {
		read, err := provenance.PlanRead(sv)
		if err != nil {
			plans = append(plans, map[string]any{"service": sv.Name, "error": err.Error()})
			continue
		}
		if read == nil {
			continue // no source declared — omit from the plan
		}
		entry := map[string]any{
			"service":       sv.Name,
			"revision_from": read.Method,
			"reads_by":      read.Note,
		}
		if sv.Source != nil {
			entry["repo"] = provenanceRepo(sv.Source.Repo)
			entry["branch"] = provenance.Branch(sv.Source)
		}
		plans = append(plans, entry)
	}
	return jsonString(plans)
}

func provenanceRepo(repo string) string {
	if !strings.Contains(repo, "://") {
		return repo
	}
	address, err := url.Parse(repo)
	if err != nil {
		return ""
	}
	address.User = nil
	address.RawQuery = ""
	address.ForceQuery = false
	address.Fragment = ""
	address.RawFragment = ""
	return address.String()
}

func (s *Server) toolPreviews(raw json.RawMessage) (string, error) {
	var args struct {
		Expired bool `json:"expired"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", err
	}
	reg, err := s.loadRegistry()
	if err != nil {
		return "", err
	}
	entries, err := preview.List(reg, s.now())
	if err != nil {
		return "", err
	}
	if args.Expired {
		entries = preview.Expired(entries, false)
	}
	return previewSummary(entries)
}

func previewSummary(entries []preview.Entry) (string, error) {
	for i := range entries {
		entries[i].Argv = nil
		entries[i].Dir = ""
	}
	return jsonString(entries)
}

func (s *Server) toolReap(raw json.RawMessage) (string, error) {
	var args struct {
		Project string `json:"project"`
		Env     string `json:"env"`
		Expired bool   `json:"expired"`
	}
	if err := json.Unmarshal(raw, &args); err != nil {
		return "", err
	}
	reg, err := s.loadRegistry()
	if err != nil {
		return "", err
	}
	entries, err := preview.List(reg, s.now())
	if err != nil {
		return "", err
	}
	var targets []preview.Entry
	switch {
	case args.Expired && args.Project == "" && args.Env == "":
		targets = preview.Expired(entries, true)
	case !args.Expired && args.Project != "" && args.Env != "":
		key := args.Project + "/" + args.Env
		for _, entry := range preview.Expired(entries, false) {
			if entry.Key() == key {
				targets = append(targets, entry)
			}
		}
		if len(targets) == 0 {
			return "", fmt.Errorf("%s is not an expired preview", key)
		}
	default:
		return "", fmt.Errorf("set expired=true for bulk planning, or provide project and env")
	}
	return previewSummary(targets)
}

type planTarget struct {
	Project string          `json:"project"`
	Env     string          `json:"env"`
	Service json.RawMessage `json:"service"`
}

func (t planTarget) serviceName() (*string, error) {
	if t.Service == nil {
		return nil, nil
	}
	var service *string
	if err := json.Unmarshal(t.Service, &service); err != nil {
		return nil, fmt.Errorf("invalid service: %w", err)
	}
	if service == nil || strings.TrimSpace(*service) == "" {
		return nil, fmt.Errorf("service must be a nonempty name when provided")
	}
	return service, nil
}

func (s *Server) toolJoinCommand(raw json.RawMessage) (string, error) {
	var args planTarget
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return "", err
	}
	service, err := args.serviceName()
	if err != nil {
		return "", err
	}
	reg, err := s.loadRegistry()
	if err != nil {
		return "", err
	}
	m, err := reg.JoinTarget(args.Project, args.Env, service)
	if err != nil {
		return "", err
	}
	svc := m.Service
	plan, err := connect.Build(svc, connect.Options{DefaultUser: s.Cfg.DefaultSSHUser, Tailnet: s.Cfg.Tailnet})
	if err != nil {
		return "", err
	}
	// Never resolve/emit the secret value; report the redacted command + pointer.
	return jsonString(map[string]any{
		"project":      m.Env.Project,
		"env":          m.Env.Env,
		"service":      svc.Name,
		"backend":      svc.Connect,
		"command":      plan.String(),
		"note":         plan.Note,
		"needs_secret": plan.NeedsSecret,
	})
}

func (s *Server) toolDeployPlan(raw json.RawMessage) (string, error) {
	var args struct {
		planTarget
		All bool `json:"all"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&args); err != nil {
		return "", err
	}
	service, err := args.serviceName()
	if err != nil {
		return "", err
	}
	if service == nil && !args.All {
		return "", fmt.Errorf("provide a service name or set all=true")
	}
	name := ""
	if service != nil {
		name = *service
	}
	reg, err := s.loadRegistry()
	if err != nil {
		return "", err
	}
	env, svcs, err := reg.DeployTargets(args.Project, args.Env, name, args.All)
	if err != nil {
		return "", err
	}
	var plans []map[string]any
	for _, sv := range svcs {
		p, err := deploy.Build(sv)
		if err != nil {
			return "", fmt.Errorf("deploy %s/%s: %w", env.Key(), sv.Name, err)
		}
		plan := map[string]any{
			"project": env.Project,
			"env":     env.Env,
			"service": sv.Name,
			"backend": sv.Deploy.Method,
		}
		switch sv.Deploy.Method {
		case "files", "compose":
			plan["host"] = sv.Host
			plan["path"] = sv.Deploy.Path
			if sv.Deploy.After != "" {
				plan["after_hook"] = true
			}
			if sv.Deploy.Migrate != "" {
				plan["migration"] = true
			}
		case "render":
			plan["provider_id"] = sv.ProviderID
			if sv.Deploy.Service != "" {
				plan["provider_id"] = sv.Deploy.Service
			}
		case "script":
			plan["local"] = true
		}
		if p.HasAppEnv() {
			plan["app_env"] = map[string]any{"path": p.AppEnvPath(), "keys": p.AppEnvKeys()}
		}
		if len(sv.Deploy.Retire) > 0 {
			plan["retire"] = sv.Deploy.Retire
		}
		if names := p.EnvFileNames(); len(names) > 0 {
			var envFiles []map[string]any
			for _, name := range names {
				envFiles = append(envFiles, map[string]any{"path": p.EnvFilePath(name), "keys": p.EnvFiles[name]})
			}
			plan["env_files"] = envFiles
		}
		if len(p.Files) > 0 {
			var files []map[string]any
			for _, f := range p.Files {
				file := map[string]any{"path": p.DestPath(f), "mode": fmt.Sprintf("%04o", f.Mode), "src": f.Local}
				if fi, err := os.Stat(f.Local); err == nil {
					file["size"] = fi.Size()
				}
				files = append(files, file)
			}
			plan["files"] = files
		}
		if a := p.Archive; a != nil {
			archive := map[string]any{"checkout": a.Checkout, "ref": a.Ref(), "paths": a.Paths}
			if a.Pin != "" {
				archive["revision"] = a.Pin
			}
			plan["archive"] = archive
		}
		if l := p.Login; l != nil {
			plan["registry_login"] = map[string]any{"host": l.Host, "username": l.Username}
		}
		plans = append(plans, plan)
	}
	return jsonString(plans)
}

func ok(id json.RawMessage, result any) *rpcResponse {
	return &rpcResponse{JSONRPC: "2.0", ID: id, Result: result}
}

func errorResponse(id json.RawMessage, code int, msg string) *rpcResponse {
	return &rpcResponse{JSONRPC: "2.0", ID: id, Error: &rpcError{Code: code, Message: msg}}
}

func toolResult(text string, isError bool) map[string]any {
	return map[string]any{
		"content": []map[string]any{{"type": "text", "text": text}},
		"isError": isError,
	}
}
