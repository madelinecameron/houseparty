package registry

import (
	"fmt"
	"maps"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/secrets"
)

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

// envKeyRe is what a secret's logical name must look like: a compose deploy
// writes it to the box as an environment variable of that name.
var envKeyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// fullSHA is a full commit id, as source.revision must be.
var fullSHA = regexp.MustCompile(`^[0-9a-f]{40}$`)

var validConnect = map[ConnectMethod]bool{
	ConnectTailscaleSSH: true,
	ConnectSSH:          true,
	ConnectRenderSSH:    true,
	ConnectProviderAPI:  true,
}

var validRole = map[Role]bool{
	RoleApp: true, RoleWorker: true, RolePostgres: true,
	RoleRedis: true, RoleProxy: true, RoleCron: true,
	RoleMachine: true, RoleOther: true,
}

// Validate checks structural invariants of a single env manifest. It aggregates
// every problem it finds so the user fixes them in one pass.
func (e *Env) Validate() error {
	var errs []string
	add := func(f string, a ...any) { errs = append(errs, fmt.Sprintf(f, a...)) }

	// A pointer is valid iff something can actually resolve it, so the set of
	// accepted schemes is the resolver chain rather than a list kept in step by
	// hand. A scheme with no resolver now fails here instead of at deploy time.
	resolvers := secrets.Default()
	knownSchemes := strings.Join(secrets.Schemes(), ", ")

	if e.Project == "" {
		add("project: required")
	} else if !nameRe.MatchString(e.Project) {
		add("project %q: must be lowercase alphanumeric/hyphen", e.Project)
	}
	if e.Env == "" {
		add("env: required")
	} else if !nameRe.MatchString(e.Env) {
		add("env %q: must be lowercase alphanumeric/hyphen", e.Env)
	}
	if len(e.Services) == 0 && len(e.Machines) == 0 && len(e.Jobs) == 0 && e.Dev == nil {
		add("services, machines or jobs: at least one required without a dev working copy")
	}
	if e.Dev != nil && strings.TrimSpace(e.Dev.Path) == "" {
		add("dev.path: required for a working copy")
	}
	validateLifecycle(add, e)
	validateMachines(add, e)
	validateJobs(add, e)

	seen := map[string]bool{}
	for i, s := range e.Services {
		where := fmt.Sprintf("services[%d]", i)
		if s == nil {
			add("%s: service required", where)
			continue
		}
		if s.Name == "" {
			add("%s: name required", where)
		} else {
			where = fmt.Sprintf("service %q", s.Name)
			if !nameRe.MatchString(s.Name) {
				add("%s: name must be lowercase alphanumeric/hyphen", where)
			}
			if seen[s.Name] {
				add("%s: duplicate service name", where)
			}
			seen[s.Name] = true
		}
		if s.Role == "" {
			s.Role = RoleOther
		} else if !validRole[s.Role] {
			add("%s: unknown role %q", where, s.Role)
		}
		if s.Connect == "" {
			add("%s: connect required", where)
		} else if !validConnect[s.Connect] {
			add("%s: unknown connect %q", where, s.Connect)
		}
		// Shellable methods need somewhere to connect to.
		if s.Shellable() && s.Host == "" && s.Provider != "render" {
			add("%s: connect %q requires a host", where, s.Connect)
		}
		// A database reached by API must expose a way to build its client URL.
		if s.Connect == ConnectProviderAPI && (s.Role == RolePostgres || s.Role == RoleRedis) {
			if s.ConnectionSecret == "" && s.Host == "" {
				add("%s: managed %s needs connection_secret or host", where, s.Role)
			}
		}
		for _, k := range slices.Sorted(maps.Keys(s.Secrets)) {
			if !envKeyRe.MatchString(k) {
				add("%s: secret name %q must be an environment variable name ([A-Za-z_][A-Za-z0-9_]*)", where, k)
			}
		}
		checkEnv := func(field string, values map[string]string) {
			for _, k := range slices.Sorted(maps.Keys(values)) {
				v := values[k]
				if !envKeyRe.MatchString(k) {
					add("%s: %s name %q must be an environment variable name ([A-Za-z_][A-Za-z0-9_]*)", where, field, k)
				}
				if _, both := s.Secrets[k]; field == "env" && both {
					add("%s: %q is in both env and secrets — keep it in one", where, k)
				}
				switch {
				case strings.ContainsAny(v, "\n\r"):
					add("%s: %s %q must be a single line", where, field, k)
				case resolvers.CanResolve(v):
					add("%s: %s %q is a secret pointer — literal config goes in env, credentials go in secrets as pointers", where, field, k)
				case looksLikeRawSecret(v):
					add("%s: %s %q looks like a raw secret — literal config goes in env, credentials go in secrets as pointers (%s)", where, field, k, knownSchemes)
				}
			}
		}
		checkEnv("env", s.Env)
		if s.Deploy != nil {
			checkEnv("deploy.env", s.Deploy.Env)
		}
		pointers := append([]string{s.ConnectionSecret}, mapValues(s.Secrets)...)
		if s.Deploy != nil && s.Deploy.Registry != nil {
			pointers = append(pointers, s.Deploy.Registry.Password)
		}
		for _, ptr := range pointers {
			if ptr == "" {
				continue
			}
			switch {
			case resolvers.CanResolve(ptr):
			case looksLikeRawSecret(ptr):
				add("%s: %q looks like a raw secret — store a pointer (%s) instead", where, redact(ptr), knownSchemes)
			default:
				add("%s: %q is not a resolvable secret pointer — use one of: %s", where, redact(ptr), knownSchemes)
			}
		}
		if s.SSHJump != "" && s.Connect != ConnectSSH {
			add("%s: ssh_jump applies only to connect ssh, not %q", where, s.Connect)
		}
		validateChecks(add, s, where)
		validateSource(add, s, where)
		validateDeploy(add, s, where, filepath.Dir(e.SourceFile))
		validateServiceMeta(add, e, s, where)
	}

	if len(errs) > 0 {
		return fmt.Errorf("invalid manifest:\n    - %s", strings.Join(errs, "\n    - "))
	}
	return nil
}

func validateLifecycle(add func(string, ...any), e *Env) {
	lifecycle := e.Lifecycle
	if lifecycle == nil {
		return
	}
	if lifecycle.Kind != "preview" {
		add("lifecycle.kind %q: must be preview", lifecycle.Kind)
	}
	if e.Env == "prod" {
		add("lifecycle: prod cannot be disposable")
	}
	if lifecycle.ExpiresAt == "" {
		add("lifecycle.expires_at: required")
	} else if _, err := time.Parse(time.RFC3339, lifecycle.ExpiresAt); err != nil {
		add("lifecycle.expires_at %q: must be RFC3339", lifecycle.ExpiresAt)
	}
	if lifecycle.AutoReap && lifecycle.Reap == nil {
		add("lifecycle.auto_reap: requires lifecycle.reap")
	}
	if lifecycle.Reap == nil {
		return
	}
	if len(lifecycle.Reap.Argv) == 0 {
		add("lifecycle.reap.argv: at least one argument required")
	}
	for i, arg := range lifecycle.Reap.Argv {
		if strings.TrimSpace(arg) == "" {
			add("lifecycle.reap.argv[%d]: cannot be empty", i)
		}
	}
}

// validateDeploy checks the compose-only deploy fields: a registry login with
// all three parts, and files that exist locally and land inside deploy.path.
// manifestDir anchors relative srcs; it is "." for an env with no file yet.
func validateDeploy(add func(string, ...any), s *Service, where, manifestDir string) {
	d := s.Deploy
	if d == nil {
		return
	}
	if (d.Registry != nil || len(d.Files) > 0) && d.Method != "compose" {
		add("%s: deploy.registry and deploy.files apply only to method compose, not %q", where, d.Method)
	}
	if r := d.Registry; r != nil {
		if strings.TrimSpace(r.Host) == "" {
			add("%s: deploy.registry.host: required", where)
		}
		if strings.TrimSpace(r.Username) == "" {
			add("%s: deploy.registry.username: required", where)
		}
		if r.Password == "" {
			add("%s: deploy.registry.password: required (a secret pointer)", where)
		}
	}
	dests := map[string]bool{}
	for i := range d.Files {
		f := &d.Files[i]
		at := fmt.Sprintf("%s: deploy.files[%d]", where, i)
		if f.Src == "" {
			add("%s.src: required", at)
		} else {
			f.LocalPath = f.Src
			if !filepath.IsAbs(f.Src) {
				f.LocalPath = filepath.Join(manifestDir, f.Src)
			}
			if fi, err := os.Stat(f.LocalPath); err != nil {
				add("%s.src %q: %v", at, f.Src, err)
			} else if !fi.Mode().IsRegular() {
				add("%s.src %q: not a regular file", at, f.Src)
			}
		}
		switch clean := path.Clean(f.Dest); {
		case f.Dest == "":
			add("%s.dest: required", at)
		case path.IsAbs(f.Dest) || clean == ".." || strings.HasPrefix(clean, "../") || slices.Contains(strings.Split(f.Dest, "/"), ".."):
			add("%s.dest %q: must be a path inside deploy.path (relative, no '..')", at, f.Dest)
		case clean == "." || strings.HasSuffix(f.Dest, "/"):
			add("%s.dest %q: must name a file", at, f.Dest)
		case clean == "app.env":
			add("%s.dest: app.env is written from the service's secrets", at)
		case dests[clean]:
			add("%s.dest %q: duplicate", at, f.Dest)
		default:
			dests[clean] = true
		}
		if _, err := f.FileMode(); err != nil {
			add("%s.%v", at, err)
		}
	}
	validateEnvFiles(add, s, where, dests)
	validateMigrate(add, s, where)
	validateFilesDeploy(add, s, where)
	validateRollback(add, s, where)
	validateMigrations(add, s, where)
	validateRetire(add, s, where)
}

var (
	// retireNever are trees nothing is retired from.
	retireNever = []string{"proc", "sys", "dev", "boot"}
	// retireShallow are directories whose direct children are too broad to
	// retire, such as /etc/systemd or /home/bot.
	retireShallow = []string{"etc", "usr", "var", "bin", "sbin", "lib", "lib64", "home", "run"}
)

// validateRetire checks deploy.retire: a method that runs on a box, and
// exact absolute paths that are narrow enough to delete as root without
// taking the service or the system with them.
func validateRetire(add func(string, ...any), s *Service, where string) {
	d := s.Deploy
	if len(d.Retire) == 0 {
		return
	}
	if d.Method != "compose" && d.Method != "files" {
		add("%s: deploy.retire applies only to methods compose and files, not %q", where, d.Method)
	}
	if s.Host == "" || (s.Connect != ConnectSSH && s.Connect != ConnectTailscaleSSH) {
		add("%s: deploy.retire needs a host reached by ssh or tailscale-ssh", where)
	}
	for i, p := range d.Retire {
		bad := func(why string) {
			add("%s: deploy.retire[%d] %q: %s", where, i, p, why)
		}
		if !path.IsAbs(p) || path.Clean(p) != p {
			bad("must be an absolute path with no '..', '//' or trailing slash")
			continue
		}
		seg := strings.Split(p, "/")[1:]
		switch {
		case strings.ContainsAny(p, "*?["):
			bad("globs are not expanded; list each path")
		case len(seg) < 2:
			bad("is a top-level directory")
		case slices.Contains(retireNever, seg[0]):
			bad("nothing under /" + seg[0] + " can be retired")
		case len(seg) == 2 && slices.Contains(retireShallow, seg[0]):
			bad("is too broad; name a path at least three levels deep under /" + seg[0])
		case slices.Contains(seg, ".ssh"):
			bad("ssh keys and settings are not retired by a deploy")
		case d.Path != "" && (p == path.Clean(d.Path) || strings.HasPrefix(path.Clean(d.Path), p+"/")):
			bad("contains deploy.path")
		}
	}
}

var envFileNameRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// validateEnvFiles checks deploy.env_files: compose only, plain file names
// that collide with nothing else written into deploy.path, and keys that the
// service's env or secrets define.
func validateEnvFiles(add func(string, ...any), s *Service, where string, dests map[string]bool) {
	d := s.Deploy
	if len(d.EnvFiles) == 0 {
		return
	}
	if d.Method != "compose" {
		add("%s: deploy.env_files applies only to method compose, not %q", where, d.Method)
		return
	}
	for _, name := range slices.Sorted(maps.Keys(d.EnvFiles)) {
		at := fmt.Sprintf("%s: deploy.env_files[%q]", where, name)
		switch {
		case !envFileNameRe.MatchString(name):
			add("%s: must be a plain file name (letters, digits, '.', '_', '-'; no '/')", at)
		case name == "app.env":
			add("%s: app.env is written from all of the service's env and secrets", at)
		case dests[name]:
			add("%s: deploy.files also writes this file", at)
		}
		keys := d.EnvFiles[name]
		if len(keys) == 0 {
			add("%s: list at least one key", at)
		}
		seen := map[string]bool{}
		for _, k := range keys {
			_, plain := s.Env[k]
			_, secret := s.Secrets[k]
			if !plain && !secret {
				add("%s: key %q is not in the service's env or secrets", at, k)
			}
			if seen[k] {
				add("%s: key %q is listed twice", at, k)
			}
			seen[k] = true
		}
	}
}

var composeServiceRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)

// validateMigrate checks deploy.migrate: compose only, and a compose service
// other than the one the deploy starts.
func validateMigrate(add func(string, ...any), s *Service, where string) {
	d := s.Deploy
	switch {
	case d.Migrate == "":
	case d.Method != "compose":
		add("%s: deploy.migrate applies only to method compose, not %q", where, d.Method)
	case !composeServiceRe.MatchString(d.Migrate):
		add("%s: deploy.migrate %q: must be a compose service name", where, d.Migrate)
	case d.Migrate == d.Service:
		add("%s: deploy.migrate %q: must be a one-shot service, not deploy.service", where, d.Migrate)
	}
}

// validateRollback checks that a service with deploy.rollback has a health
// check to judge the deploy by and a method that can put the old one back. A
// compose deploy without deploy.service rolls back the whole stack.
// validateChecks refuses a check with no command or a time limit that is not
// a duration up to MaxCheckTimeout. The YAML decoder already refuses a
// duplicate check name.
func validateChecks(add func(string, ...any), s *Service, where string) {
	for _, name := range slices.Sorted(maps.Keys(s.Checks)) {
		c := s.Checks[name]
		if c == nil || strings.TrimSpace(c.Cmd) == "" {
			add("%s: check %q: cmd required", where, name)
			continue
		}
		if c.Timeout == "" {
			continue
		}
		d, err := time.ParseDuration(c.Timeout)
		switch {
		case err != nil:
			add("%s: check %q: timeout %q must be a duration such as 60s", where, name, c.Timeout)
		case d > MaxCheckTimeout:
			add("%s: check %q: timeout %s is over the %s limit", where, name, c.Timeout, MaxCheckTimeout)
		}
	}
}

func validateRollback(add func(string, ...any), s *Service, where string) {
	d := s.Deploy
	if !d.Rollback {
		return
	}
	if h := s.Health; h == nil || (h.HTTP == "" && h.TCP == "" && h.Cmd == "") {
		add("%s: deploy.rollback needs a health check (health.http, health.tcp or health.cmd)", where)
	}
	switch d.Method {
	case "files":
	case "compose":
	default:
		add("%s: deploy.rollback applies only to methods compose and files, not %q", where, d.Method)
	}
}

// validateFilesDeploy checks method files: a checkout to ship from, an
// absolute destination, a host to reach, and no files-only fields elsewhere.
// The checkout is not looked up here; it exists only on the deploying machine.
func validateFilesDeploy(add func(string, ...any), s *Service, where string) {
	d := s.Deploy
	if d.Method != "files" {
		if d.Checkout != "" || len(d.Paths) > 0 || d.RunAs != "" || d.After != "" || len(d.Prune) > 0 {
			add("%s: deploy.checkout, paths, run_as, after and prune apply only to method files, not %q", where, d.Method)
		}
		return
	}
	for i, p := range d.Prune {
		clean := path.Clean(p)
		if p == "" || path.IsAbs(p) || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") || slices.Contains(strings.Split(p, "/"), "..") {
			add("%s: deploy.prune[%d] %q: must be a path inside deploy.path (relative, no '..', not '.')", where, i, p)
		}
	}
	if d.Checkout == "" {
		add("%s: deploy.checkout: required for method files (the local git clone to ship from)", where)
	}
	if !path.IsAbs(d.Path) {
		add("%s: deploy.path %q: method files needs an absolute path on the box", where, d.Path)
	}
	if s.Host == "" || (s.Connect != ConnectSSH && s.Connect != ConnectTailscaleSSH) {
		add("%s: method files needs a host reached by ssh or tailscale-ssh", where)
	}
}

var validRevisionFrom = map[string]bool{
	RevisionFromImageLabel: true, RevisionFromRenderAPI: true,
	RevisionFromFile: true,
}

// validateSource checks the optional source block: a known revision_from, and
// that the chosen reader has what it needs (a shell for the box-based readers,
// a render id for render-api). repo is public metadata and needs no secret guard.
func validateSource(add func(string, ...any), s *Service, where string) {
	src := s.Source
	if src == nil {
		return
	}
	for i, p := range src.Paths {
		clean := path.Clean(p)
		if p == "" || path.IsAbs(p) || clean == "." || clean == ".." || strings.HasPrefix(clean, "../") {
			add("%s: source.paths[%d] %q: must be a path inside the repository (relative, no '..', not '.')", where, i, p)
		}
	}
	if src.Revision != "" && !fullSHA.MatchString(src.Revision) {
		add("%s: source.revision %q: must be a full 40-character commit", where, src.Revision)
	}
	if src.RevisionFrom == "" {
		return // repo/branch documented, but no drift-reading configured — allowed
	}
	if !validRevisionFrom[src.RevisionFrom] {
		add("%s: unknown source.revision_from %q (image-label|render-api|file)", where, src.RevisionFrom)
		return
	}
	if src.Repo == "" {
		add("%s: source.revision_from is set but source.repo is empty (nothing to compare against)", where)
	}
	switch src.RevisionFrom {
	case RevisionFromRenderAPI:
		if s.ProviderID == "" && (s.Deploy == nil || s.Deploy.Service == "") {
			add("%s: source.revision_from=render-api needs provider_id or deploy.service (the srv-... id)", where)
		}
	case RevisionFromFile, RevisionFromImageLabel:
		if !s.Shellable() {
			add("%s: source.revision_from=%q reads the box over a shell, but connect=%q has none", where, src.RevisionFrom, s.Connect)
		}
	}
}

func mapValues(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for _, v := range m {
		out = append(out, v)
	}
	return out
}

// looksLikeRawSecret distinguishes the alarming kind of unresolvable pointer —
// postgres://user:pass@host, redis://:pass@host — from a mere typo, so the two
// get different advice. Callers check resolvability first, so anything reaching
// here already has no resolver.
func looksLikeRawSecret(s string) bool {
	return strings.Contains(s, "://") && strings.Contains(s, "@") && strings.Contains(s, ":")
}

func redact(s string) string {
	if len(s) <= 12 {
		return "***"
	}
	return s[:8] + "…***"
}
