package mcp

import (
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/authstore"
	"github.com/madelinecameron/houseparty/internal/devkit"
	"github.com/madelinecameron/houseparty/internal/registry"
)

// devToolDefs are the local-development tools.
//
// These exist as MCP tools rather than as a CLI convention on purpose: an agent
// should not have to be taught a command vocabulary or generate shell for it.
// The tool arrives with a schema, and there is nothing to remember.
//
// Naming and classification follow the rule stated in tools.go:
// houseparty_<family>_<operation>, a class marker on every description, and a
// verb enum only inside houseparty_dev_run, where the six contract verbs are
// one call parameterized by a string. dev_list, dev_check and the three auth
// operations take different arguments, so each is its own tool.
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
				"verb":    enumStr("up", "down", "logs", "status", "url", "test"),
				"project": str,
			}, []string{"verb"}),
		},
		{
			"name": "houseparty_dev_check",
			"description": classRead + "Report whether a project's working copy conforms to the development contract, " +
				"and which required verbs are missing or mis-implemented. Static: does not start anything.",
			"inputSchema": obj(props{"project": str}, nil),
		},
		{
			"name": "houseparty_auth_get",
			"description": classRead + "Get the login for a project's local development app so you can sign in through " +
				"its normal login form or API, as a person would. Returns the least privileged seat unless " +
				"a role is named — prefer that, and only ask for a higher role when the task genuinely " +
				"needs it. IMPORTANT: this is a cache, not a source of truth. A hit can be stale because " +
				"the dev database was reset since; `stale` and `worked_at` tell you. On a miss, or when " +
				"the credential fails, register through the app's own signup flow and record what you used " +
				"with houseparty_auth_add. Never expect a dev-only login bypass to exist.",
			"inputSchema": obj(props{
				"project": str,
				"role":    enumStr("readonly", "member", "owner"),
			}, []string{"project"}),
		},
		{
			"name": "houseparty_auth_add",
			"description": classAct + "Record the credential you just registered with, so the next session does not " +
				"have to sign up again. Call this immediately after a successful registration.",
			"inputSchema": obj(props{
				"project":  str,
				"username": str,
				"password": str,
				"role":     enumStr("readonly", "member", "owner"),
				"totp":     str,
				"url":      str,
				"note":     str,
			}, []string{"project", "username", "password"}),
		},
		{
			"name": "houseparty_auth_worked",
			"description": classAct + "Confirm that a stored credential just logged in successfully. This is what " +
				"keeps the cache honest — without it, every credential looks unverified and later sessions " +
				"cannot tell a good entry from a stale one.",
			"inputSchema": obj(props{"project": str, "username": str}, []string{"project", "username"}),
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
	case "houseparty_auth_get":
		out, err := s.toolAuthGet(raw)
		return out, true, err
	case "houseparty_auth_add":
		out, err := s.toolAuthAdd(raw)
		return out, true, err
	case "houseparty_auth_worked":
		out, err := s.toolAuthWorked(raw)
		return out, true, err
	}
	return "", false, nil
}

func (s *Server) devEnv(project string) (*registry.Env, string, error) {
	reg, err := s.loadRegistry()
	if err != nil {
		return nil, "", err
	}
	var candidates []string
	for _, e := range reg.Envs {
		if e.Dev == nil {
			continue
		}
		candidates = append(candidates, e.Project)
		if project == "" || strings.EqualFold(e.Project, project) {
			dir, err := s.devDir(e)
			if err != nil {
				return nil, "", err
			}
			if project != "" || len(candidates) == 1 {
				return e, dir, nil
			}
		}
	}
	if project == "" {
		return nil, "", fmt.Errorf("name a project; those with a working copy: %s",
			strings.Join(candidates, ", "))
	}
	return nil, "", fmt.Errorf("no project %q with a local working copy; known: %s",
		project, strings.Join(candidates, ", "))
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
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", err
	}
	if _, err := devkit.Lookup(a.Verb); err != nil {
		return "", err
	}
	env, dir, err := s.devEnv(a.Project)
	if err != nil {
		return "", err
	}

	// `up` genuinely can take minutes on a cold image pull, so the ceiling is
	// generous — but it is a ceiling, because an agent blocked forever on a
	// hung start is worse than one told the start hung.
	timeout := 10 * time.Minute
	if a.Verb != "up" {
		timeout = 2 * time.Minute
	}

	cmd := exec.Command(env.Dev.RunnerOrDefault(), a.Verb)
	cmd.Dir = dir
	done := make(chan struct{})
	var out []byte
	var runErr error
	go func() {
		out, runErr = cmd.CombinedOutput()
		close(done)
	}()

	select {
	case <-done:
	case <-time.After(timeout):
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
		return "", fmt.Errorf("`%s %s` in %s did not finish within %s — it may be waiting on something interactive, or `up` may not be returning once ready",
			env.Dev.RunnerOrDefault(), a.Verb, dir, timeout)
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

// --- auth --------------------------------------------------------------------

func openAuth() (*authstore.Store, error) {
	path, err := authstore.DefaultPath()
	if err != nil {
		return nil, err
	}
	return authstore.Open(path)
}

func (s *Server) toolAuthGet(raw json.RawMessage) (string, error) {
	var a struct {
		Project string `json:"project"`
		Role    string `json:"role"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", err
	}
	store, err := openAuth()
	if err != nil {
		return "", err
	}

	role := a.Role
	signup := ""
	if reg, err := s.loadRegistry(); err == nil {
		for _, e := range reg.Envs {
			if strings.EqualFold(e.Project, a.Project) && e.Dev != nil {
				signup = e.Dev.Signup
				if role == "" {
					role = e.Dev.Auth
				}
				break
			}
		}
	}

	cred, ok := store.Get(a.Project, role)
	if !ok {
		return jsonString(map[string]any{
			"found":   false,
			"project": a.Project,
			"signup":  signup,
			"next": "no credential stored — register through the app's own signup flow, then call " +
				"houseparty_auth_add with what you used. There is no dev login bypass to look for.",
		})
	}
	return jsonString(map[string]any{
		"found":     true,
		"project":   cred.Project,
		"username":  cred.Username,
		"password":  cred.Password,
		"role":      cred.Role,
		"totp":      cred.TOTP,
		"url":       cred.URL,
		"note":      cred.Note,
		"worked_at": cred.WorkedAt,
		"stale":     cred.Stale(time.Now(), authstore.StaleAfter),
		"signup":    signup,
		"next": "log in through the app's normal login form or API. On success call " +
			"houseparty_auth_worked. On failure the account was probably removed with the dev " +
			"database — register again and call houseparty_auth_add.",
	})
}

func (s *Server) toolAuthAdd(raw json.RawMessage) (string, error) {
	var c authstore.Credential
	if err := json.Unmarshal(raw, &c); err != nil {
		return "", err
	}
	store, err := openAuth()
	if err != nil {
		return "", err
	}
	if err := store.Add(c); err != nil {
		return "", err
	}
	if err := store.Save(); err != nil {
		return "", err
	}
	return jsonString(map[string]any{
		"stored": true, "project": c.Project, "username": c.Username, "role": c.Role,
		"next": "call houseparty_auth_worked once you have logged in with it",
	})
}

func (s *Server) toolAuthWorked(raw json.RawMessage) (string, error) {
	var a struct {
		Project  string `json:"project"`
		Username string `json:"username"`
	}
	if err := json.Unmarshal(raw, &a); err != nil {
		return "", err
	}
	store, err := openAuth()
	if err != nil {
		return "", err
	}
	if !store.Worked(a.Project, a.Username, time.Now()) {
		return "", fmt.Errorf("no stored credential for %s / %s — add it first", a.Project, a.Username)
	}
	if err := store.Save(); err != nil {
		return "", err
	}
	return jsonString(map[string]any{"confirmed": true, "project": a.Project, "username": a.Username})
}
