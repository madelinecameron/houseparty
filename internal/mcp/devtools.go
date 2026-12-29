package mcp

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/devkit"
	"github.com/madelinecameron/houseparty/internal/registry"
)

var runVerbs = []string{"up", "down", "logs", "status", "url", "test"}

func devToolDefs() []map[string]any {
	str := map[string]any{"type": "string"}
	return []map[string]any{
		{
			"name": "houseparty_dev_list",
			"description": classRead + "List every project with a local working copy, where it is, and whether it " +
				"answers the development contract. Start here when you do not know what a project is called.",
			"inputSchema": obj(props{}, nil),
		},
		{
			"name": "houseparty_dev_run",
			"description": classAct + "Run a development contract verb against a project's working copy. " +
				"`up`, `down` and `test` change what is running; `logs`, `status` and `url` only observe. " +
				"`up` starts everything and does not return until the project is usable; it is idempotent, " +
				"so running it when already up is safe. `url` tells you where it is listening — use it " +
				"instead of assuming a port. `logs` is bounded and does not follow. `down` stops it and " +
				"preserves data. `status` exits non-zero when the project is not up.",
			"inputSchema": obj(props{
				"verb":    enumStr(runVerbs...),
				"project": str,
			}, []string{"verb", "project"}),
		},
		{
			"name": "houseparty_dev_check",
			"description": classRead + "Report whether a project's working copy conforms to the development contract, " +
				"and which required verbs are missing or mis-implemented. Static: does not start anything.",
			"inputSchema": obj(props{"project": str}, nil),
		},
	}
}

func (s *Server) dispatchDev(name string, raw json.RawMessage) (string, bool, error) {
	switch name {
	case "houseparty_dev_list":
		out, err := s.toolDevList()
		return out, true, err
	case "houseparty_dev_run":
		out, err := s.toolDev(raw)
		return out, true, err
	case "houseparty_dev_check":
		out, err := s.toolDevCheck(raw)
		return out, true, err
	}
	return "", false, nil
}

func (s *Server) devEnv(project string) (*registry.Env, string, error) {
	reg, err := s.loadRegistry()
	if err != nil {
		return nil, "", err
	}
	var matches []*registry.Env
	var available []string
	for _, env := range reg.Envs {
		if env.Dev == nil {
			continue
		}
		available = append(available, env.Key())
		if project == "" || env.Project == project {
			matches = append(matches, env)
		}
	}
	switch len(matches) {
	case 0:
		return nil, "", fmt.Errorf("no working copy for project %q; declared in: %s", project, strings.Join(available, ", "))
	case 1:
		env := matches[0]
		dir, err := s.devDir(env)
		return env, dir, err
	default:
		return nil, "", fmt.Errorf("project %q matches more than one working copy; declared in: %s", project, strings.Join(available, ", "))
	}
}

func (s *Server) devDir(env *registry.Env) (string, error) {
	p := env.Dev.Path
	if strings.HasPrefix(p, "~") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		p = filepath.Join(home, strings.TrimPrefix(p, "~"))
	}
	if !filepath.IsAbs(p) {
		p = filepath.Join(s.Cfg.RegistryPath, p)
	}
	return filepath.Clean(p), nil
}

func (s *Server) toolDevList() (string, error) {
	reg, err := s.loadRegistry()
	if err != nil {
		return "", err
	}
	type row struct {
		Project  string   `json:"project"`
		Path     string   `json:"path"`
		Present  bool     `json:"working_copy_present"`
		Conforms bool     `json:"conforms"`
		Missing  []string `json:"missing_verbs,omitempty"`
		Signup   string   `json:"signup,omitempty"`
	}
	var rows []row
	for _, e := range reg.Envs {
		if e.Dev == nil {
			continue
		}
		dir, err := s.devDir(e)
		if err != nil {
			continue
		}
		r := row{Project: e.Project, Path: dir, Signup: e.Dev.Signup}
		if fi, err := os.Stat(dir); err == nil && fi.IsDir() {
			r.Present = true
			if rep, err := devkit.Check(dir); err == nil {
				r.Conforms, r.Missing = rep.Conforms(), rep.Missing
			}
		}
		rows = append(rows, r)
	}
	return jsonString(rows)
}

func (s *Server) toolDev(raw json.RawMessage) (string, error) {
	var a struct {
		Verb    string `json:"verb"`
		Project string `json:"project"`
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.DisallowUnknownFields()
	if err := dec.Decode(&a); err != nil {
		return "", err
	}
	if !slices.Contains(runVerbs, a.Verb) || strings.TrimSpace(a.Project) == "" {
		return "", fmt.Errorf("provide an exact project name and a supported development verb")
	}
	env, dir, err := s.devEnv(a.Project)
	if err != nil {
		return "", err
	}

	timeout := 10 * time.Minute
	if a.Verb != "up" {
		timeout = 2 * time.Minute
	}
	ctx, cancel := context.WithTimeout(context.Background(), timeout)
	defer cancel()
	cmd := exec.CommandContext(ctx, env.Dev.RunnerOrDefault(), a.Verb)
	cmd.Dir = dir
	cmd.WaitDelay = time.Second
	out, runErr := cmd.CombinedOutput()
	if ctx.Err() == context.DeadlineExceeded {
		return "", fmt.Errorf("`%s %s` in %s did not finish within %s", env.Dev.RunnerOrDefault(), a.Verb, dir, timeout)
	}

	result := map[string]any{
		"project": env.Project,
		"dir":     dir,
		"verb":    a.Verb,
		"ok":      runErr == nil,
		"output":  tailOutput(string(out), 200),
	}
	if runErr != nil {
		result["error"] = runErr.Error()
	}
	return jsonString(result)
}

// tailOutput bounds what comes back. A verb that floods is a contract
// violation, but the tool should survive one rather than flooding the agent.
func tailOutput(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) <= n {
		return strings.Join(lines, "\n")
	}
	kept := lines[len(lines)-n:]
	return fmt.Sprintf("[%d earlier lines omitted]\n%s", len(lines)-n, strings.Join(kept, "\n"))
}

func (s *Server) toolDevCheck(raw json.RawMessage) (string, error) {
	var a struct {
		Project string `json:"project"`
	}
	_ = json.Unmarshal(raw, &a)
	env, dir, err := s.devEnv(a.Project)
	if err != nil {
		return "", err
	}
	rep, err := devkit.Check(dir)
	if err != nil {
		return "", err
	}
	return jsonString(map[string]any{
		"project":  env.Project,
		"path":     dir,
		"conforms": rep.Conforms(),
		"missing":  rep.Missing,
		"findings": rep.Findings,
		"targets":  rep.Targets,
	})
}
