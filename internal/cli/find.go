package cli

import (
	"fmt"
	"sort"
	"strings"

	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/ui"
)

var cmdFind = &Command{
	Name:  "find",
	Args:  "<project> <env> [service]",
	Short: "Show an environment (or one service): hosts, connection info, metadata",
	Long: `Resolve a project/env and print everything houseparty knows about it —
services, hosts, how to reach each, deploy method, and secret *pointers*
(never the secret values). Names may be unambiguous prefixes:

  houseparty find acme prod
  houseparty find dd prod db
  houseparty find acme prod --json`,
	Run: runFind,
}

func runFind(ctx *Context, args []string) error {
	m, err := ctx.resolve(args, "optional")
	if err != nil {
		return err
	}
	if ctx.JSON {
		if m.Service != nil {
			return ctx.writeJSON(m.Service)
		}
		return ctx.writeJSON(m.Env)
	}
	if m.Service != nil {
		printService(ctx, m.Env, m.Service, false)
		return nil
	}
	printEnv(ctx, m.Env)
	return nil
}

func printEnv(ctx *Context, e *registry.Env) {
	w := ctx.Out
	title := fmt.Sprintf("%s %s", ui.Bold(e.Project), ui.Cyan(e.Env))
	fmt.Fprintf(w, "%s\n", title)
	meta := []string{}
	if e.Owner != "" {
		meta = append(meta, "owner "+e.Owner)
	}
	if e.Region != "" {
		meta = append(meta, "region "+e.Region)
	}
	if e.Stack != "" {
		meta = append(meta, "stack "+e.Stack)
	}
	if len(meta) > 0 {
		fmt.Fprintln(w, ui.Dim(strings.Join(meta, "  ·  ")))
	}
	fmt.Fprintln(w, ui.Dim("source: "+e.SourceFile))
	fmt.Fprintln(w)

	t := ui.NewTable("SERVICE", "ROLE", "PROVIDER", "CONNECT", "ADDRESS")
	for _, s := range e.Services {
		t.Row(s.Name, string(s.Role), orDash(s.Provider), string(s.Connect), address(s))
	}
	t.Render(w)
	fmt.Fprintln(w)
	fmt.Fprintf(w, "%s houseparty join %s %s [service]\n", ui.Dim("→"), e.Project, e.Env)
}

func printService(ctx *Context, e *registry.Env, s *registry.Service, brief bool) {
	w := ctx.Out
	fmt.Fprintf(w, "%s / %s / %s\n", ui.Bold(e.Project), ui.Cyan(e.Env), ui.Bold(s.Name))
	kv := func(k, v string) {
		if v != "" {
			fmt.Fprintf(w, "  %-14s %s\n", k, v)
		}
	}
	kv("role", string(s.Role))
	if st := s.StatusOrDefault(); st != registry.StatusActive {
		kv("status", fmt.Sprintf("%s (%s)", st, s.StatusReason))
	}
	kv("machine", s.Machine)
	kv("provider", s.Provider)
	kv("connect", string(s.Connect))
	kv("host", address(s))
	if s.User != "" {
		kv("user", s.User)
	}
	if s.ProviderID != "" {
		kv("provider_id", s.ProviderID)
	}
	if len(s.Tags) > 0 {
		kv("tags", strings.Join(s.Tags, " "))
	}
	if len(s.DependsOn) > 0 {
		kv("depends_on", strings.Join(s.DependsOn, " "))
	}
	if s.Deploy != nil {
		kv("deploy", deployDesc(s.Deploy))
	}
	if s.Backups != nil {
		kv("backups", strings.TrimSpace(s.Backups.Schedule+" "+s.Backups.Retention))
	}
	if s.ConnectionSecret != "" {
		kv("conn secret", secretLine(ctx, s.ConnectionSecret))
	}
	if len(s.Secrets) > 0 {
		names := make([]string, 0, len(s.Secrets))
		for k := range s.Secrets {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, n := range names {
			kv("secret:"+n, secretLine(ctx, s.Secrets[n]))
		}
	}
	if len(s.Env) > 0 {
		names := make([]string, 0, len(s.Env))
		for k := range s.Env {
			names = append(names, k)
		}
		sort.Strings(names)
		for _, n := range names {
			kv("env:"+n, s.Env[n])
		}
	}
	if len(s.Meta) > 0 {
		keys := make([]string, 0, len(s.Meta))
		for k := range s.Meta {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		for _, k := range keys {
			kv("meta:"+k, s.Meta[k])
		}
	}
	if !brief {
		fmt.Fprintln(w)
		if s.Shellable() {
			fmt.Fprintf(w, "%s houseparty join %s %s %s\n", ui.Dim("→"), e.Project, e.Env, s.Name)
		} else if s.Role == registry.RolePostgres || s.Role == registry.RoleRedis {
			fmt.Fprintf(w, "%s houseparty join %s %s %s  %s\n", ui.Dim("→"), e.Project, e.Env, s.Name, ui.Dim("(opens client)"))
		}
	}
}

// secretLine shows a pointer and whether it is resolvable in this environment,
// without ever fetching or printing the value.
func secretLine(ctx *Context, pointer string) string {
	status := ui.Yellow("(no resolver)")
	if ctx.Resolver != nil {
		if r, ok := ctx.Resolver.(interface{ CanResolve(string) bool }); ok && r.CanResolve(pointer) {
			status = ui.Green("(resolvable)")
		} else {
			status = ui.Yellow("(unknown scheme)")
		}
	}
	return fmt.Sprintf("%s %s", pointer, status)
}

func address(s *registry.Service) string {
	if s.Host == "" {
		if s.ProviderID != "" {
			return ui.Dim(s.Provider + ":" + s.ProviderID)
		}
		return ui.Dim("(managed)")
	}
	if s.Port != 0 {
		return fmt.Sprintf("%s:%d", s.Host, s.Port)
	}
	return s.Host
}

func deployDesc(d *registry.Deploy) string {
	switch d.Method {
	case "render":
		return "render " + d.Service
	case "compose", "script":
		if d.Path != "" {
			return d.Method + " @ " + d.Path
		}
	}
	return d.Method
}

func orDash(s string) string {
	if s == "" {
		return "-"
	}
	return s
}
