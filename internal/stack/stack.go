// Package stack renders an "idealized stack" template into three artifacts: a
// cloud-init bootstrap script for a fresh box, the docker-compose file that
// describes what actually runs on it, and a registry manifest that makes the
// resulting services immediately find-able and join-able. Templates live in the
// embedded stacks/ dir (or a user override dir) so the opinionated default is
// versioned and swappable.
package stack

import (
	"embed"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/madelinecameron/houseparty/internal/registry"
	"gopkg.in/yaml.v3"
)

//go:embed all:builtin
var builtin embed.FS

// Stack is a parsed template.
type Stack struct {
	Name        string `yaml:"name"`
	Description string `yaml:"description"`
	Base        struct {
		OS string `yaml:"os"`
	} `yaml:"base"`
	Services []*registry.Service `yaml:"services"`
	// Compose is the docker-compose file for the box, kept as its own artifact
	// rather than buried in a bootstrap heredoc so it can be reviewed, diffed,
	// and copied to the box independently. Bootstrap splices it in at ${compose}.
	Compose string `yaml:"compose"`
	// Backup is a script that installs the box's scheduled backups. It is its
	// own artifact so it can be run on a box that predates it; Bootstrap
	// splices it in at ${backup} so a new box gets it on first boot.
	Backup    string `yaml:"backup"`
	Bootstrap string `yaml:"bootstrap"`
}

// Vars are the substitution values for rendering.
type Vars struct {
	Project   string
	Env       string
	Hostname  string // MagicDNS short name for the box
	TSAuthKey string // Tailscale auth key (pre-tagged); may be a placeholder
	TSTags    string // comma-separated advertise-tags
}

// List returns the names of available stacks (builtin + override dir).
func List(overrideDir string) []string {
	seen := map[string]bool{}
	var names []string
	entries, _ := builtin.ReadDir("builtin")
	for _, e := range entries {
		if n := stackName(e.Name()); n != "" {
			seen[n] = true
			names = append(names, n)
		}
	}
	if overrideDir != "" {
		if fis, err := os.ReadDir(overrideDir); err == nil {
			for _, fi := range fis {
				if n := stackName(fi.Name()); n != "" && !seen[n] {
					seen[n] = true
					names = append(names, n)
				}
			}
		}
	}
	sort.Strings(names)
	return names
}

func stackName(file string) string {
	ext := strings.ToLower(filepath.Ext(file))
	if ext != ".yaml" && ext != ".yml" {
		return ""
	}
	return strings.TrimSuffix(file, filepath.Ext(file))
}

// Load reads a stack by name. An override dir (e.g. ./stacks) takes precedence
// over the embedded builtins so users can customize their idealized stack.
func Load(name, overrideDir string) (*Stack, error) {
	if overrideDir != "" {
		for _, ext := range []string{".yaml", ".yml"} {
			p := filepath.Join(overrideDir, name+ext)
			if data, err := os.ReadFile(p); err == nil {
				return parse(data)
			}
		}
	}
	for _, ext := range []string{".yaml", ".yml"} {
		if data, err := builtin.ReadFile("builtin/" + name + ext); err == nil {
			return parse(data)
		}
	}
	return nil, fmt.Errorf("unknown stack %q (available: %s)", name, strings.Join(List(overrideDir), ", "))
}

func parse(data []byte) (*Stack, error) {
	var s Stack
	if err := yaml.Unmarshal(data, &s); err != nil {
		return nil, fmt.Errorf("parse stack: %w", err)
	}
	if s.Name == "" {
		return nil, fmt.Errorf("stack: name required")
	}
	return &s, nil
}

// Rendered is the result of applying Vars to a Stack.
type Rendered struct {
	Bootstrap string
	Compose   string
	Backup    string
	Env       *registry.Env
}

// Render substitutes vars into the compose file and the bootstrap script, and
// scaffolds a manifest Env whose services point at the new box.
func (s *Stack) Render(v Vars) (*Rendered, error) {
	if v.Project == "" || v.Env == "" {
		return nil, fmt.Errorf("render: project and env are required")
	}
	repl := strings.NewReplacer(
		"${project}", v.Project,
		"${env}", v.Env,
		"${hostname}", v.Hostname,
		"${tsauthkey}", v.TSAuthKey,
		"${tstags}", v.TSTags,
	)

	env := &registry.Env{
		Project: v.Project,
		Env:     v.Env,
		Stack:   s.Name,
	}
	for _, tmpl := range s.Services {
		svc := *tmpl // shallow copy
		svc.Host = v.Hostname
		// A template's provider is kept when it declares one. Most stacks run
		// anywhere and leave it to --provision, but a stack that is a clone of a
		// local template only makes sense on the hypervisor holding it, and
		// clearing that here would drop the fact from a manifest scaffolded
		// without --provision.
		svc.Tags = substSlice(repl, tmpl.Tags)
		if tmpl.Deploy != nil {
			d := *tmpl.Deploy
			d.Path = repl.Replace(d.Path)
			svc.Deploy = &d
		}
		env.Services = append(env.Services, &svc)
	}
	// Substitute each artifact separately, then splice: the compose file is
	// already fully rendered when it lands in the bootstrap, so a compose value
	// that legitimately contains ${...} (a runtime env var reference) is never
	// mistaken for a stack placeholder.
	compose := repl.Replace(s.Compose)
	backup := repl.Replace(s.Backup)
	bootstrap := strings.ReplaceAll(repl.Replace(s.Bootstrap), "${backup}", strings.TrimRight(backup, "\n"))
	return &Rendered{
		Bootstrap: spliceCompose(bootstrap, compose),
		Compose:   compose,
		Backup:    backup,
		Env:       env,
	}, nil
}

// spliceCompose substitutes the rendered compose file for every ${compose} in
// the bootstrap, re-indenting it to the indentation of the placeholder line so
// the result stays valid YAML inside an indented heredoc.
func spliceCompose(bootstrap, compose string) string {
	const marker = "${compose}"
	if !strings.Contains(bootstrap, marker) {
		return bootstrap
	}
	lines := strings.Split(bootstrap, "\n")
	for i, line := range lines {
		idx := strings.Index(line, marker)
		if idx < 0 {
			continue
		}
		indent := line[:idx]
		if strings.TrimSpace(indent) != "" {
			// Not a line whose only content is the placeholder; substitute inline.
			lines[i] = strings.ReplaceAll(line, marker, compose)
			continue
		}
		lines[i] = indent + strings.ReplaceAll(
			strings.TrimRight(compose, "\n"), "\n", "\n"+indent)
	}
	return strings.Join(lines, "\n")
}

func substSlice(r *strings.Replacer, in []string) []string {
	if in == nil {
		return nil
	}
	out := make([]string, len(in))
	for i, s := range in {
		out[i] = r.Replace(s)
	}
	return out
}
