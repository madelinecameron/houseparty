package registry

import (
	"encoding/json"
	"errors"
	"path"
	"strings"

	"gopkg.in/yaml.v3"
)

// Migrations is deploy.migrations: the path globs of the files in the
// service's repo that change its database, or the scalar "none" for a
// service whose old revisions always run on a newer database.
type Migrations struct {
	None  bool     `yaml:"-" json:"-"`
	Globs []string `yaml:"-" json:"-"`
}

// Matches reports whether file, a slash path in the repo, or a directory it
// is in, matches one of the globs.
func (m *Migrations) Matches(file string) bool {
	if m == nil {
		return false
	}
	for _, g := range m.Globs {
		for p := file; p != "." && p != "/" && p != ""; p = path.Dir(p) {
			if ok, _ := path.Match(g, p); ok {
				return true
			}
		}
	}
	return false
}

func (m *Migrations) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		if n.Value != "none" {
			return errors.New("deploy.migrations must be none or a list of path globs")
		}
		*m = Migrations{None: true}
		return nil
	}
	*m = Migrations{}
	return n.Decode(&m.Globs)
}

func (m Migrations) MarshalYAML() (any, error) {
	if m.None {
		return "none", nil
	}
	return m.Globs, nil
}

func (m Migrations) MarshalJSON() ([]byte, error) {
	if m.None {
		return json.Marshal("none")
	}
	return json.Marshal(m.Globs)
}

func validateMigrations(add func(string, ...any), s *Service, where string) {
	m := s.Deploy.Migrations
	if m == nil || m.None {
		return
	}
	if len(m.Globs) == 0 {
		add("%s: deploy.migrations: list at least one path glob, or say none", where)
	}
	for _, g := range m.Globs {
		if _, err := path.Match(g, ""); err != nil || strings.TrimSpace(g) == "" {
			add("%s: deploy.migrations %q: not a path glob", where, g)
			continue
		}
		// git prints clean paths relative to the repo root, which a glob
		// with ./, a leading or trailing /, or a . or .. segment never matches.
		if g != path.Clean(g) || path.IsAbs(g) || g == "." || g == ".." || strings.HasPrefix(g, "../") {
			add("%s: deploy.migrations %q: write it relative to the repo root, as git prints it, such as db/migrations", where, g)
		}
	}
}
