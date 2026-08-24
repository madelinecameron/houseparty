// Package fabric loads fabric.yaml — the one file of tailnet-level facts that
// both houseparty and poppy read: where the distribution server is, where the registry
// and poppy hub live, and the toolchain contract (which tools, at which
// versions, every machine is expected to carry).
//
// It is the desired-state half of fleet convergence. A build pipeline
// publishes binaries derived from this file; each machine's converge loop
// installs them; poppy publishes what is actually installed; `houseparty fleet`
// diffs the two. fabric.yaml is git — versioned, reviewable, diffable — the
// same "git is truth" property the registry already relies on.
package fabric

import (
	"fmt"
	"os"
	"path/filepath"

	"gopkg.in/yaml.v3"
)

// Fabric is the parsed fabric.yaml.
type Fabric struct {
	// Tailnet is the MagicDNS suffix, e.g. "tailnet.example.net".
	Tailnet string `yaml:"tailnet,omitempty"`
	// Closet identifies the box that is the fleet's distribution origin — the
	// same node that carries the discovery root tag.
	Closet Closet `yaml:"closet,omitempty"`
	// Toolchain is the desired-state contract every machine reconciles against.
	Toolchain Toolchain `yaml:"toolchain,omitempty"`

	// path is the file this was loaded from (for messages); "" if none.
	path string
}

// Closet is the distribution origin.
type Closet struct {
	Host string `yaml:"host"`          // MagicDNS short name, e.g. "devbox"
	Tag  string `yaml:"tag,omitempty"` // discovery tag, e.g. "tag:distribution"
}

// Toolchain declares which tools the fleet should carry and where.
type Toolchain struct {
	// Channel is the default release channel machines track (stable | edge).
	Channel string `yaml:"channel,omitempty"`
	// Tools are the binaries every in-scope machine should have installed.
	Tools []Tool `yaml:"tools"`
}

// Tool is one entry in the toolchain contract.
type Tool struct {
	Name    string `yaml:"name" json:"name"`
	Version string `yaml:"version" json:"version"`
	// Role is free-form metadata (e.g. "agent" for daemons that get a timer).
	Role string `yaml:"role,omitempty" json:"role,omitempty"`
	// Build is the main-package path the distribution server compiles (e.g.
	// "./cmd/poppy"). Empty lets the publisher auto-detect ./cmd/<name> or the
	// module root. Unused by `houseparty fleet`.
	Build string `yaml:"build,omitempty" json:"build,omitempty"`
	// Where scopes the tool to machines carrying any of these Tailscale tags.
	// Empty means every machine is expected to have it.
	Where []string `yaml:"where,omitempty" json:"where,omitempty"`
}

// SourcePath returns the file fabric was loaded from, or "" for none.
func (f *Fabric) SourcePath() string { return f.path }

// DefaultPath returns where fabric.yaml lives absent an override: alongside the
// registry if that directory has one, else ~/.houseparty/fabric.yaml.
func DefaultPath(registryPath, configDir string) string {
	if registryPath != "" {
		cand := filepath.Join(filepath.Dir(registryPath), "fabric.yaml")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
		cand = filepath.Join(registryPath, "fabric.yaml")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	// ~/.dev-config is where the fleet keeps configuration that every machine
	// shares and chezmoi delivers — toolbox.toml and zoekt-pods.toml already
	// live there. The contract is vendored alongside them, so a machine finds
	// it without being told where it is.
	if home, err := os.UserHomeDir(); err == nil {
		cand := filepath.Join(home, ".dev-config", "fabric.yaml")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}

	return filepath.Join(configDir, "fabric.yaml")
}

// Load parses fabric.yaml at path. A missing file is a typed error so callers
// can print a helpful "no fabric.yaml — here's how to make one" message rather
// than a raw stat error.
func Load(path string) (*Fabric, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, &NotFoundError{Path: path}
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	var f Fabric
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	f.path = path
	if f.Toolchain.Channel == "" {
		f.Toolchain.Channel = "stable"
	}
	return &f, nil
}

// NotFoundError signals that fabric.yaml does not exist at the resolved path.
type NotFoundError struct{ Path string }

func (e *NotFoundError) Error() string {
	return fmt.Sprintf("no fabric.yaml at %s", e.Path)
}

// IsNotFound reports whether err is a NotFoundError.
func IsNotFound(err error) bool {
	_, ok := err.(*NotFoundError)
	return ok
}
