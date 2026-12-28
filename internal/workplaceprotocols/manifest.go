// Package workplaceprotocols loads the shared tailnet and fleet toolchain
// contract from workplace-protocols.yaml.
//
// It is the desired-state half of fleet convergence. A build pipeline
// publishes binaries derived from this file; each machine's converge loop
// installs them; poppy publishes what is actually installed; `houseparty fleet`
// diffs the two. The manifest is versioned, reviewable, and diffable in git,
// matching the registry's source-of-truth model.
package workplaceprotocols

import (
	"fmt"
	"os"
	"path/filepath"

	"github.com/madelinecameron/workplace-protocols/discovery"
	"github.com/madelinecameron/workplace-protocols/tools"
)

// Manifest is the parsed workplace-protocols.yaml.
type Manifest struct {
	Discovery *discovery.Manifest
	Toolchain tools.Catalog

	// path is the file this was loaded from (for messages); "" if none.
	path string
}

// SourcePath returns the file the manifest was loaded from, or "" for none.
func (m *Manifest) SourcePath() string { return m.path }

// DefaultPath returns where workplace-protocols.yaml lives absent an override: alongside the
// registry if that directory has one, else ~/.houseparty/workplace-protocols.yaml.
func DefaultPath(registryPath, configDir string) string {
	if registryPath != "" {
		cand := filepath.Join(filepath.Dir(registryPath), "workplace-protocols.yaml")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
		cand = filepath.Join(registryPath, "workplace-protocols.yaml")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}
	// ~/.dev-config is where the fleet keeps configuration that every machine
	// shares and chezmoi delivers — toolbox.toml and zoekt-pods.toml already
	// live there. The contract is vendored alongside them, so a machine finds
	// it without being told where it is.
	if home, err := os.UserHomeDir(); err == nil {
		cand := filepath.Join(home, ".dev-config", "workplace-protocols.yaml")
		if _, err := os.Stat(cand); err == nil {
			return cand
		}
	}

	return filepath.Join(configDir, "workplace-protocols.yaml")
}

// Load parses workplace-protocols.yaml at path. A missing file is a typed error so callers
// can print a helpful "no workplace-protocols.yaml — here's how to make one" message rather
// than a raw stat error.
func Load(path string) (*Manifest, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return nil, &NotFoundError{Path: path}
		}
		return nil, fmt.Errorf("read %s: %w", path, err)
	}
	discoveryManifest, err := discovery.Parse(data)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := discoveryManifest.Validate(); err != nil {
		return nil, fmt.Errorf("validate %s: %w", path, err)
	}
	catalog, err := tools.ParseCatalog(data)
	if err != nil {
		return nil, fmt.Errorf("parse %s: %w", path, err)
	}
	if err := catalog.Validate(); err != nil {
		return nil, fmt.Errorf("validate %s: %w", path, err)
	}
	return &Manifest{
		Discovery: discoveryManifest,
		Toolchain: *catalog,
		path:      path,
	}, nil
}

// NotFoundError signals that workplace-protocols.yaml does not exist at the resolved path.
type NotFoundError struct{ Path string }

func (e *NotFoundError) Error() string {
	return fmt.Sprintf("no workplace-protocols.yaml at %s", e.Path)
}

// IsNotFound reports whether err is a NotFoundError.
func IsNotFound(err error) bool {
	_, ok := err.(*NotFoundError)
	return ok
}
