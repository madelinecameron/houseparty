// Package secrets resolves *pointers* to secret values at call time. The
// registry only ever stores pointers (env://, file://, op://, render-env://,
// vault://), so the git repo is safe to commit and safe to hand an agent.
// Values are fetched on demand and never persisted.
package secrets

import (
	"fmt"
	"os"
	"os/exec"
	"sort"
	"strings"
)

// Resolver turns a pointer into a value. Implementations shell out to the
// relevant tool (1Password CLI, provider APIs, the environment).
type Resolver interface {
	Resolve(pointer string) (string, error)
	// CanResolve reports whether this resolver handles the pointer's scheme
	// without actually fetching (used to give good dry-run diagnostics).
	CanResolve(pointer string) bool
}

// Schemed is implemented by resolvers that handle exactly one scheme. Chain
// deliberately does not — it handles whatever its members handle. Anything
// that needs to *name* the supported schemes (validation messages, the
// registry's pointer check, docs) reads them from here, so adding a resolver
// is the only edit needed to teach the rest of the codebase about a scheme.
type Schemed interface{ Scheme() string }

// Chain tries each resolver in order.
type Chain struct{ resolvers []Resolver }

func NewChain(rs ...Resolver) *Chain { return &Chain{resolvers: rs} }

// Default returns the standard resolver chain: env, file, 1Password, Render,
// Vault.
func Default() *Chain {
	return NewChain(&EnvResolver{}, &FileResolver{}, &OnePasswordResolver{}, &RenderResolver{}, &VaultResolver{})
}

func (c *Chain) CanResolve(pointer string) bool {
	for _, r := range c.resolvers {
		if r.CanResolve(pointer) {
			return true
		}
	}
	return false
}

func (c *Chain) Resolve(pointer string) (string, error) {
	for _, r := range c.resolvers {
		if r.CanResolve(pointer) {
			return r.Resolve(pointer)
		}
	}
	return "", fmt.Errorf("no resolver for pointer %q (schemes: %s)", pointer, strings.Join(c.Schemes(), ", "))
}

// Schemes returns the schemes this chain can resolve, sorted.
func (c *Chain) Schemes() []string {
	out := make([]string, 0, len(c.resolvers))
	for _, r := range c.resolvers {
		if s, ok := r.(Schemed); ok {
			out = append(out, s.Scheme())
		}
	}
	sort.Strings(out)
	return out
}

// Schemes returns the schemes the default chain can resolve, sorted.
func Schemes() []string { return Default().Schemes() }

// scheme returns the "foo://" prefix of a pointer, or "".
func scheme(p string) string {
	if i := strings.Index(p, "://"); i >= 0 {
		return p[:i+3]
	}
	return ""
}

// EnvResolver reads env://VAR_NAME.
type EnvResolver struct{}

func (EnvResolver) Scheme() string             { return "env://" }
func (r EnvResolver) CanResolve(p string) bool { return scheme(p) == r.Scheme() }
func (r EnvResolver) Resolve(p string) (string, error) {
	name := strings.TrimPrefix(p, r.Scheme())
	v, ok := os.LookupEnv(name)
	if !ok {
		return "", fmt.Errorf("env var %q not set", name)
	}
	return v, nil
}

// FileResolver reads file:///abs/path (trimmed of trailing newline).
type FileResolver struct{}

func (FileResolver) Scheme() string             { return "file://" }
func (r FileResolver) CanResolve(p string) bool { return scheme(p) == r.Scheme() }
func (r FileResolver) Resolve(p string) (string, error) {
	path := strings.TrimPrefix(p, r.Scheme())
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(data), "\n"), nil
}

// OnePasswordResolver reads op://vault/item/field via the `op` CLI.
type OnePasswordResolver struct{}

func (OnePasswordResolver) Scheme() string             { return "op://" }
func (r OnePasswordResolver) CanResolve(p string) bool { return scheme(p) == r.Scheme() }
func (OnePasswordResolver) Resolve(p string) (string, error) {
	if _, err := exec.LookPath("op"); err != nil {
		return "", fmt.Errorf("1Password CLI (op) not found; needed for %q", p)
	}
	out, err := exec.Command("op", "read", p).Output()
	if err != nil {
		return "", fmt.Errorf("op read %s: %w", p, err)
	}
	return strings.TrimRight(string(out), "\n"), nil
}

// RenderResolver reads render-env://SERVICE_ID/VAR_NAME via the Render API.
// The API token is read from RENDER_API_KEY.
type RenderResolver struct {
	// Fetch overrides the HTTP call in tests.
	Fetch func(serviceID, key string) (string, error)
}

func (RenderResolver) Scheme() string             { return "render-env://" }
func (r RenderResolver) CanResolve(p string) bool { return scheme(p) == r.Scheme() }
func (r RenderResolver) Resolve(p string) (string, error) {
	rest := strings.TrimPrefix(p, r.Scheme())
	parts := strings.SplitN(rest, "/", 2)
	if len(parts) != 2 {
		return "", fmt.Errorf("malformed render-env pointer %q (want render-env://SERVICE_ID/VAR)", p)
	}
	if r.Fetch != nil {
		return r.Fetch(parts[0], parts[1])
	}
	return renderEnvVar(parts[0], parts[1])
}

// VaultResolver reads vault://MOUNT/PATH#FIELD from a HashiCorp Vault KV
// engine — e.g. vault://secret/acme/prod/db#password. The address comes
// from VAULT_ADDR, the token from VAULT_TOKEN or ~/.vault-token, and
// VAULT_NAMESPACE is sent when set.
type VaultResolver struct{}

func (VaultResolver) Scheme() string             { return "vault://" }
func (r VaultResolver) CanResolve(p string) bool { return scheme(p) == r.Scheme() }
func (r VaultResolver) Resolve(p string) (string, error) {
	malformed := fmt.Errorf("malformed vault pointer %q (want vault://MOUNT/PATH#FIELD)", p)
	loc, field, ok := strings.Cut(strings.TrimPrefix(p, r.Scheme()), "#")
	if !ok || field == "" {
		return "", malformed
	}
	mount, path, ok := strings.Cut(loc, "/")
	if !ok || mount == "" || path == "" {
		return "", malformed
	}
	return vaultSecret(mount, path, field)
}

// Mask returns a value safe to print: length preserved shape, contents hidden.
func Mask(v string) string {
	if v == "" {
		return ""
	}
	if len(v) <= 6 {
		return strings.Repeat("•", len(v))
	}
	return v[:2] + strings.Repeat("•", 6) + v[len(v)-2:]
}
