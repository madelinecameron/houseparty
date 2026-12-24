// Package mcp exposes houseparty over the Model Context Protocol so agents can
// query and operate infrastructure through typed tools. It speaks newline-
// delimited JSON-RPC 2.0 on stdio and depends only on the standard library.
//
// Design stance: every tool declares its class in the first token of its
// description — [read] observes, [plan] returns a command for the caller to
// run, [act] changes something. Read and plan tools act freely; the acting
// ones are few and deliberate: register writes a manifest (a reviewable git
// change), dev_run drives a local project, and the auth tools write a
// development login cache. join and deploy plan rather than execute, and no
// tool ever emits a secret value — agents get pointers, not credentials.
//
// See tools.go for the naming rule the whole catalog follows.
package mcp

import (
	"bufio"
	"bytes"
	"encoding/json"
	"fmt"
	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/connect"
	"github.com/madelinecameron/houseparty/internal/cost"
	"github.com/madelinecameron/houseparty/internal/deploy"
	"github.com/madelinecameron/houseparty/internal/fleet"
	"github.com/madelinecameron/houseparty/internal/poppybridge"
	"github.com/madelinecameron/houseparty/internal/preview"
	"github.com/madelinecameron/houseparty/internal/provenance"
	"github.com/madelinecameron/houseparty/internal/providers"
	"github.com/madelinecameron/houseparty/internal/reconcile"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/secrets"
	"github.com/madelinecameron/houseparty/internal/workplaceprotocols"
	"github.com/madelinecameron/workplace-protocols/tailnet"
	"io"
	"os"
	"strings"
	"time"
)

const protocolVersion = "2024-11-05"

// Server holds the config used to answer tool calls.
type Server struct {
	Cfg      *config.Config
	Resolver secrets.Resolver
	Version  string
	Now      func() time.Time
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
		return ok(req.ID, map[string]any{"tools": toolDefs()}), false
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
	case "houseparty_fleet":
		return s.toolFleet(rawArgs)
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
	if err != nil && (reg == nil || len(reg.Envs) == 0) {
		return nil, err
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
	return jsonString(envs)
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
		return jsonString(m.Service)
	}
	return jsonString(m.Env)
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

	in := reconcile.Inputs{}
	if tailnet.Available() {
		if st, err := tailnet.Fetch(); err == nil {
			in.Status = st
		} else {
			in.TailscaleSkipped = err.Error()
		}
	} else {
		in.TailscaleSkipped = "tailscale CLI not installed"
	}
	active, skipped := providers.Detected()
	in.ProvidersSkipped = skipped
	if len(active) > 0 {
		in.Resources, in.ProvidersChecked, _ = providers.Gather(active)
		readings, _ := providers.GatherGuests(active)
		for _, r := range readings {
			in.Guests = append(in.Guests, reconcile.Guest{
				Provider:    r.Provider,
				ID:          r.ID,
				Name:        r.Name,
				Hostname:    r.Hostname,
				TailnetAddr: r.TailnetAddr,
			})
		}
	}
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
			entry["repo"] = sv.Source.Repo
			entry["branch"] = provenance.Branch(sv.Source)
		}
		plans = append(plans, entry)
	}
	return jsonString(plans)
}

func (s *Server) toolFleet(_ json.RawMessage) (string, error) {
	path := s.Cfg.WorkplaceProtocolsPath
	if path == "" {
		path = workplaceprotocols.DefaultPath(s.Cfg.RegistryPath, config.ConfigDir())
	}
	manifest, err := workplaceprotocols.Load(path)
	if workplaceprotocols.IsNotFound(err) {
		return jsonString(map[string]any{"configured": false, "note": err.Error() + "; fleet is not configured"})
	}
	if err != nil {
		return "", err
	}
	if len(manifest.Toolchain.Tools) == 0 {
		return "", fmt.Errorf("%s has no toolchain.tools", manifest.SourcePath())
	}

	var machines []poppybridge.MachineTools
	note := ""
	if poppybridge.Available() {
		if f, err := poppybridge.Load(5 * time.Second); err == nil {
			machines = f.Installed()
		} else {
			note = "poppy status --json failed: " + err.Error()
		}
	} else {
		note = "poppy not on PATH — installed versions unknown"
	}

	var tagsOf func(string) []string
	if tailnet.Available() {
		if st, err := tailnet.Fetch(); err == nil {
			tagsOf = func(m string) []string {
				if n := st.Lookup(m); n != nil {
					return n.Tags
				}
				return nil
			}
		}
	}

	rep := fleet.Reconcile(manifest.Toolchain, machines, tagsOf)
	out := map[string]any{
		"channel":   manifest.Toolchain.Channel,
		"converged": rep.Converged(),
		"machines":  rep.Rows,
		"contract":  rep.Contract,
	}
	if note != "" {
		out["note"] = note
	}
	return jsonString(out)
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
	return jsonString(targets)
}

func (s *Server) toolJoinCommand(raw json.RawMessage) (string, error) {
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
	svc := m.Service
	if svc == nil {
		svc = m.Env.Primary()
		if svc == nil {
			return "", fmt.Errorf("%s has no joinable service", m.Env.Key())
		}
	}
	plan, err := connect.Build(svc, connect.Options{DefaultUser: s.Cfg.DefaultSSHUser, Tailnet: s.Cfg.Tailnet})
	if err != nil {
		return "", err
	}
	// Never resolve/emit the secret value; report the redacted command + pointer.
	return jsonString(map[string]any{
		"service":      svc.Name,
		"command":      plan.String(),
		"note":         plan.Note,
		"needs_secret": plan.NeedsSecret,
	})
}

func (s *Server) toolDeployPlan(raw json.RawMessage) (string, error) {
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
		for _, sv := range m.Env.Services {
			if sv.Deploy != nil {
				svcs = append(svcs, sv)
			}
		}
	}
	var plans []map[string]any
	for _, sv := range svcs {
		p, err := deploy.Build(sv)
		if err != nil {
			plans = append(plans, map[string]any{"service": sv.Name, "error": err.Error()})
			continue
		}
		plan := map[string]any{"service": sv.Name, "command": p.Argv, "dir": p.Dir, "note": p.Note}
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
