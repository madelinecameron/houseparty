// Package secrets resolves *pointers* to secret values at call time. The
// registry only ever stores pointers (op://, render-env://, env://, file://),
// so the git repo is safe to commit and safe to hand an agent. Values are
// fetched on demand and never persisted.
package secrets

import (
	"fmt"
	"os"
	"os/exec"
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

// Chain tries each resolver in order.
type Chain struct{ resolvers []Resolver }

func NewChain(rs ...Resolver) *Chain { return &Chain{resolvers: rs} }

// Default returns the standard resolver chain: env, file, 1Password, Render.
func Default() *Chain {
	return NewChain(&EnvResolver{}, &FileResolver{}, &OnePasswordResolver{}, &RenderResolver{})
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
	return "", fmt.Errorf("no resolver for pointer %q (schemes: env://, file://, op://, render-env://)", pointer)
}

// scheme returns the "foo://" prefix of a pointer, or "".
func scheme(p string) string {
	if i := strings.Index(p, "://"); i >= 0 {
		return p[:i+3]
	}
	return ""
}

// EnvResolver reads env://VAR_NAME.
type EnvResolver struct{}

func (EnvResolver) CanResolve(p string) bool { return scheme(p) == "env://" }
func (EnvResolver) Resolve(p string) (string, error) {
	name := strings.TrimPrefix(p, "env://")
	v, ok := os.LookupEnv(name)
	if !ok {
		return "", fmt.Errorf("env var %q not set", name)
	}
	return v, nil
}

// FileResolver reads file:///abs/path (trimmed of trailing newline).
type FileResolver struct{}

func (FileResolver) CanResolve(p string) bool { return scheme(p) == "file://" }
func (FileResolver) Resolve(p string) (string, error) {
	path := strings.TrimPrefix(p, "file://")
	data, err := os.ReadFile(path)
	if err != nil {
		return "", err
	}
	return strings.TrimRight(string(data), "\n"), nil
}

// OnePasswordResolver reads op://vault/item/field via the `op` CLI.
type OnePasswordResolver struct{}

func (OnePasswordResolver) CanResolve(p string) bool { return scheme(p) == "op://" }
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

func (RenderResolver) CanResolve(p string) bool { return scheme(p) == "render-env://" }
func (r RenderResolver) Resolve(p string) (string, error) {
	rest := strings.TrimPrefix(p, "render-env://")
	parts := strings.SplitN(rest, "/", 2)
	if len(parts) != 2 {
		return "", fmt.Errorf("malformed render-env pointer %q (want render-env://SERVICE_ID/VAR)", p)
	}
	if r.Fetch != nil {
		return r.Fetch(parts[0], parts[1])
	}
	return renderEnvVar(parts[0], parts[1])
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
