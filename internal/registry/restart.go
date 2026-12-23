package registry

import (
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"time"

	"gopkg.in/yaml.v3"
)

// DefaultDrainWait is how long a restart waits for a drained service when
// restart.wait is left out.
const DefaultDrainWait = 10 * time.Minute

// Restart is a service's restart: block. The scalar "never" keeps
// restart-service from restarting the service. The mapping form tells the
// service a restart is coming and lets it finish its work first.
type Restart struct {
	Never bool `yaml:"-" json:"-"`
	// Drain tells the service a restart is coming: it stops taking new work.
	Drain *Probe `yaml:"drain,omitempty" json:"drain,omitempty"`
	// Ready answers {"ready": bool, "running": n, "detail": "..."}.
	Ready *Probe `yaml:"ready,omitempty" json:"ready,omitempty"`
	// Resume undoes Drain when the restart does not go ahead.
	Resume *Probe `yaml:"resume,omitempty" json:"resume,omitempty"`
	// Wait is how long to wait for Ready, as a Go duration; default 10m.
	Wait string `yaml:"wait,omitempty" json:"wait,omitempty"`
}

// Probe is a command run on the service's box or a URL asked from it.
type Probe struct {
	Cmd string `yaml:"cmd,omitempty" json:"cmd,omitempty"`
	URL string `yaml:"url,omitempty" json:"url,omitempty"`
}

// Drains reports whether the service declares a drain.
func (r *Restart) Drains() bool { return r != nil && !r.Never && r.Drain != nil }

// WaitOrDefault is Wait parsed, or DefaultDrainWait.
func (r *Restart) WaitOrDefault() time.Duration {
	if d, err := time.ParseDuration(r.Wait); err == nil && d > 0 {
		return d
	}
	return DefaultDrainWait
}

func (r *Restart) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		if n.Value != "never" {
			return errors.New(`restart must be never or a mapping with drain, ready, resume and wait`)
		}
		*r = Restart{Never: true}
		return nil
	}
	if err := knownKeys(n, "restart", "drain", "ready", "resume", "wait"); err != nil {
		return err
	}
	type plain Restart
	return n.Decode((*plain)(r))
}

func (p *Probe) UnmarshalYAML(n *yaml.Node) error {
	if err := knownKeys(n, "restart probe", "cmd", "url"); err != nil {
		return err
	}
	type plain Probe
	return n.Decode((*plain)(p))
}

// knownKeys refuses a mapping key not in keys. Node.Decode does not keep the
// loader's KnownFields, so a typo would silently fall back to a default.
func knownKeys(n *yaml.Node, what string, keys ...string) error {
	if n.Kind != yaml.MappingNode {
		return nil
	}
	for i := 0; i < len(n.Content); i += 2 {
		if k := n.Content[i].Value; !slices.Contains(keys, k) {
			return fmt.Errorf("line %d: %s has no field %q", n.Content[i].Line, what, k)
		}
	}
	return nil
}

func (r Restart) MarshalYAML() (any, error) {
	if r.Never {
		return "never", nil
	}
	type plain Restart
	return plain(r), nil
}

func (r Restart) MarshalJSON() ([]byte, error) {
	if r.Never {
		return json.Marshal("never")
	}
	type plain Restart
	return json.Marshal(plain(r))
}

func validateRestart(add func(string, ...any), where string, r *Restart) {
	if r == nil || r.Never {
		return
	}
	probe := func(name string, p *Probe, required bool) {
		switch {
		case p == nil && required:
			add("%s: restart.%s: required", where, name)
		case p != nil && (p.Cmd == "") == (p.URL == ""):
			add("%s: restart.%s: set one of cmd or url", where, name)
		}
	}
	probe("drain", r.Drain, true)
	probe("ready", r.Ready, true)
	probe("resume", r.Resume, true)
	if d, err := time.ParseDuration(r.Wait); r.Wait != "" && (err != nil || d <= 0) {
		add("%s: restart.wait %q must be a duration such as 10m", where, r.Wait)
	}
}
