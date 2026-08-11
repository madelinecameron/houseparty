package registry

import (
	"fmt"
	"regexp"
	"strings"
)

var nameRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*$`)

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
	if len(e.Services) == 0 {
		add("services: at least one required")
	}

	seen := map[string]bool{}
	for i, s := range e.Services {
		where := fmt.Sprintf("services[%d]", i)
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
		for _, ptr := range append([]string{s.ConnectionSecret}, mapValues(s.Secrets)...) {
			if ptr == "" {
				continue
			}
			if looksLikeRawSecret(ptr) {
				add("%s: %q looks like a raw secret — store a pointer (op://, render-env://, env://) instead", where, redact(ptr))
			}
		}
		validateSource(add, s, where)
	}

	if len(errs) > 0 {
		return fmt.Errorf("invalid manifest:\n    - %s", strings.Join(errs, "\n    - "))
	}
	return nil
}

var validRevisionFrom = map[string]bool{
	RevisionFromKamal: true, RevisionFromRenderAPI: true,
	RevisionFromFile: true, RevisionFromImageLabel: true,
}

// validateSource checks the optional source block: a known revision_from, and
// that the chosen reader has what it needs (a shell for the box-based readers,
// a render id for render-api). repo is public metadata and needs no secret guard.
func validateSource(add func(string, ...any), s *Service, where string) {
	src := s.Source
	if src == nil {
		return
	}
	if src.RevisionFrom == "" {
		return // repo/branch documented, but no drift-reading configured — allowed
	}
	if !validRevisionFrom[src.RevisionFrom] {
		add("%s: unknown source.revision_from %q (kamal|render-api|file|image-label)", where, src.RevisionFrom)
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
	case RevisionFromKamal, RevisionFromFile, RevisionFromImageLabel:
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

// looksLikeRawSecret is a guard against committing plaintext credentials. A
// valid pointer has a known scheme; anything else that smells like a URL with
// an embedded password is rejected.
func looksLikeRawSecret(s string) bool {
	for _, scheme := range []string{"op://", "render-env://", "env://", "vault://", "aws-sm://", "gcp-sm://", "file://"} {
		if strings.HasPrefix(s, scheme) {
			return false
		}
	}
	// postgres://user:pass@host, redis://:pass@host, etc.
	if strings.Contains(s, "://") && strings.Contains(s, "@") && strings.Contains(s, ":") {
		return true
	}
	return false
}

func redact(s string) string {
	if len(s) <= 12 {
		return "***"
	}
	return s[:8] + "…***"
}
