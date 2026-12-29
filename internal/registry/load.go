package registry

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Registry is the in-memory view of every environment manifest found on disk.
type Registry struct {
	Root string
	Envs []*Env
}

// Load walks root recursively and parses every *.yaml/*.yml manifest into an
// Env. Files that fail to parse or validate are reported together so one bad
// file does not hide the rest.
func Load(root string) (*Registry, error) {
	info, err := os.Stat(root)
	if err != nil {
		return nil, fmt.Errorf("registry path %q: %w", root, err)
	}
	if !info.IsDir() {
		return nil, fmt.Errorf("registry path %q is not a directory", root)
	}

	reg := &Registry{Root: root}
	var problems []string
	// Parse failures are held by path until every manifest has loaded: a YAML
	// file that a deploy.files src points at (a compose override kept beside
	// its manifest) is a payload, not a broken manifest.
	failed := map[string]string{}

	err = filepath.WalkDir(root, func(path string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			// Skip dotdirs (.git, .houseparty) and their contents.
			if d.Name() != "." && strings.HasPrefix(d.Name(), ".") {
				return filepath.SkipDir
			}
			// ops/ at the root holds registry policy files and a tests/ dir
			// holds fixtures; neither is a manifest.
			if path == filepath.Join(root, "ops") || d.Name() == "tests" {
				return filepath.SkipDir
			}
			return nil
		}
		ext := strings.ToLower(filepath.Ext(path))
		if ext != ".yaml" && ext != ".yml" {
			return nil
		}
		base := filepath.Base(path)
		if strings.HasPrefix(base, ".") {
			return nil
		}
		// workplace-protocols.yaml is the shared control-plane contract, not a
		// service manifest; it lives at the registry root by design.
		if path == filepath.Join(root, "workplace-protocols.yaml") {
			return nil
		}
		env, err := loadFile(path)
		if err != nil {
			failed[filepath.Clean(path)] = fmt.Sprintf("  %s: %v", relOrAbs(root, path), err)
			return nil
		}
		reg.Envs = append(reg.Envs, env)
		return nil
	})
	if err != nil {
		return nil, err
	}

	for _, e := range reg.Envs {
		for _, s := range e.Services {
			if s.Deploy == nil {
				continue
			}
			for _, f := range s.Deploy.Files {
				delete(failed, filepath.Clean(f.Local()))
			}
		}
	}
	for _, path := range slices.Sorted(maps.Keys(failed)) {
		problems = append(problems, failed[path])
	}
	for _, e := range reg.Envs {
		for _, s := range e.Services {
			s.readComposeName()
		}
	}

	sort.Slice(reg.Envs, func(i, j int) bool {
		return reg.Envs[i].Key() < reg.Envs[j].Key()
	})

	if dup := reg.duplicateKeys(); dup != "" {
		problems = append(problems, dup)
	}
	problems = append(problems, reg.link()...)
	if len(problems) > 0 {
		return reg, fmt.Errorf("registry loaded with %d problem(s):\n%s", len(problems), strings.Join(problems, "\n"))
	}
	return reg, nil
}

func loadFile(path string) (*Env, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return decodeManifest(data, path)
}

func decodeManifest(data []byte, path string) (*Env, error) {
	var env Env
	dec := yaml.NewDecoder(bytes.NewReader(data))
	dec.KnownFields(true) // surface typos in field names rather than silently dropping
	if err := dec.Decode(&env); err != nil {
		return nil, fmt.Errorf("parse: %w", err)
	}
	var extra yaml.Node
	if err := dec.Decode(&extra); !errors.Is(err, io.EOF) {
		if err != nil {
			return nil, fmt.Errorf("parse: %w", err)
		}
		return nil, fmt.Errorf("parse: expected a single YAML document")
	}
	env.SourceFile = path
	if err := env.Validate(); err != nil {
		return nil, err
	}
	return &env, nil
}

func (r *Registry) duplicateKeys() string {
	seen := map[string]string{}
	var dups []string
	for _, e := range r.Envs {
		if prev, ok := seen[e.Key()]; ok {
			dups = append(dups, fmt.Sprintf("  duplicate env %q defined in both %s and %s",
				e.Key(), relOrAbs(r.Root, prev), relOrAbs(r.Root, e.SourceFile)))
			continue
		}
		seen[e.Key()] = e.SourceFile
	}
	return strings.Join(dups, "\n")
}

func relOrAbs(root, path string) string {
	if rel, err := filepath.Rel(root, path); err == nil {
		return rel
	}
	return path
}

// Projects returns the distinct project names, sorted.
func (r *Registry) Projects() []string {
	seen := map[string]bool{}
	var out []string
	for _, e := range r.Envs {
		if !seen[e.Project] {
			seen[e.Project] = true
			out = append(out, e.Project)
		}
	}
	sort.Strings(out)
	return out
}

// EnvsOf returns every environment for a project, sorted by env name.
func (r *Registry) EnvsOf(project string) []*Env {
	var out []*Env
	for _, e := range r.Envs {
		if e.Project == project {
			out = append(out, e)
		}
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Env < out[j].Env })
	return out
}
