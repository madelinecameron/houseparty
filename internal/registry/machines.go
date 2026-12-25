package registry

import (
	"encoding/json"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Machine is one host the registry knows about: a cloud server, a Proxmox
// guest, the Proxmox host itself. Its name is its hostname and its tailnet
// name, and is unique across the whole registry.
type Machine struct {
	Name         string `yaml:"name" json:"name"`
	Class        string `yaml:"class" json:"class"`
	Provider     string `yaml:"provider" json:"provider"`
	ProviderID   string `yaml:"provider_id,omitempty" json:"provider_id"`
	Status       Status `yaml:"status,omitempty" json:"status"`
	StatusReason string `yaml:"status_reason,omitempty" json:"status_reason"`
	Until        string `yaml:"until,omitempty" json:"until,omitempty"`
}

var validClass = []string{"production", "internal", "infra", "ci", "dev", "home"}

var validMachineProvider = []string{"proxmox", "vultr", "hetzner", "physical"}

// Helper reports whether the service is a per-host fleet helper: a files
// deploy whose every path is a fleet-* directory.
func (s *Service) Helper() bool {
	d := s.Deploy
	if d == nil || d.Method != "files" || len(d.Paths) == 0 {
		return false
	}
	for _, p := range d.Paths {
		if !strings.HasPrefix(p, "fleet-") {
			return false
		}
	}
	return true
}

// LogSelectors returns the declared logs, with the compose project and
// service derived from a compose deploy when there is one. The project is the
// compose file's name: when the registry holds the file, otherwise the base
// name of deploy.path, which is what compose uses by default.
func (s *Service) LogSelectors() Logs {
	var l Logs
	if s.Logs != nil {
		l = *s.Logs
	}
	if d := s.Deploy; d != nil && d.Method == "compose" {
		l.ComposeProject = s.composeName
		if l.ComposeProject == "" && d.Path != "" {
			l.ComposeProject = composeProjectName(path.Base(d.Path))
		}
		l.ComposeService = d.Service
	}
	return l
}

// composeProjectName applies compose's own normalization of a default
// project name: lowercase, keeping only letters, digits, '-' and '_'.
func composeProjectName(dir string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(dir) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
			b.WriteRune(r)
		}
	}
	return strings.TrimLeft(b.String(), "-_")
}

var composeFileNames = []string{"compose.yaml", "compose.yml", "docker-compose.yaml", "docker-compose.yml"}

// readComposeName fills composeName from a compose file the deploy ships
// into the root of deploy.path. A file that cannot be read leaves it empty.
func (s *Service) readComposeName() {
	d := s.Deploy
	if d == nil || d.Method != "compose" {
		return
	}
	for _, f := range d.Files {
		if !slices.Contains(composeFileNames, path.Clean(f.Dest)) {
			continue
		}
		data, err := os.ReadFile(f.Local())
		if err != nil {
			return
		}
		var doc struct {
			Name string `yaml:"name"`
		}
		if yaml.Unmarshal(data, &doc) == nil {
			s.composeName = doc.Name
		}
		return
	}
}

// MarshalJSON writes the service with its defaults and derived fields filled
// in, so readers of `ls --json` never see null where a list or object is due.
func (s *Service) MarshalJSON() ([]byte, error) {
	type plain Service
	deps := s.DependsOn
	if deps == nil {
		deps = []string{}
	}
	return json.Marshal(struct {
		*plain
		Helper    bool     `json:"helper"`
		Status    Status   `json:"status"`
		DependsOn []string `json:"depends_on"`
		Logs      Logs     `json:"logs"`
	}{(*plain)(s), s.Helper(), s.StatusOrDefault(), deps, s.LogSelectors()})
}

// MarshalJSON writes empty inventory lists as [] rather than null.
func (e *Env) MarshalJSON() ([]byte, error) {
	type plain Env
	machines, services, jobs := e.Machines, e.Services, e.Jobs
	if machines == nil {
		machines = []*Machine{}
	}
	if services == nil {
		services = []*Service{}
	}
	if jobs == nil {
		jobs = []*Job{}
	}
	return json.Marshal(struct {
		*plain
		Machines []*Machine `json:"machines"`
		Services []*Service `json:"services"`
		Jobs     []*Job     `json:"jobs"`
	}{(*plain)(e), machines, services, jobs})
}

var serviceRefRe = regexp.MustCompile(`^[a-z0-9][a-z0-9-]*/[a-z0-9][a-z0-9-]*/[a-z0-9][a-z0-9-]*$`)

var unitRe = regexp.MustCompile(`^[A-Za-z0-9@._:-]+\.(service|timer|socket|target|path|mount)$`)

// validateMachines checks the env's own machines: names, enums, and no name
// twice. Uniqueness across the registry is checked by the loader.
func validateMachines(add func(string, ...any), e *Env) {
	seen := map[string]bool{}
	for i, m := range e.Machines {
		where := fmt.Sprintf("machines[%d]", i)
		if m == nil {
			add("%s: machine required", where)
			continue
		}
		if m.Name == "" {
			add("%s: name required", where)
		} else {
			where = fmt.Sprintf("machine %q", m.Name)
			if !nameRe.MatchString(m.Name) || len(m.Name) > 63 {
				add("%s: name must be a host name (lowercase alphanumeric/hyphen, at most 63)", where)
			}
			if seen[m.Name] {
				add("%s: duplicate machine name", where)
			}
			seen[m.Name] = true
		}
		if !slices.Contains(validClass, m.Class) {
			add("%s: class %q must be one of %s", where, m.Class, strings.Join(validClass, ", "))
		}
		if !slices.Contains(validMachineProvider, m.Provider) {
			add("%s: provider %q must be one of %s", where, m.Provider, strings.Join(validMachineProvider, ", "))
		}
		if m.ProviderID == "" && m.Provider != "physical" && m.Provider != "" {
			add("%s: provider_id required for provider %s", where, m.Provider)
		}
		validateStatus(add, where, m.Status, m.StatusReason, m.Until)
	}
}

// validateServiceMeta checks machine, status, depends_on and logs on one
// service. Whether the machine and the dependencies exist is checked by the
// loader, which sees every manifest.
func validateServiceMeta(add func(string, ...any), e *Env, s *Service, where string) {
	if s.Machine != "" {
		if !nameRe.MatchString(s.Machine) {
			add("%s: machine %q must be a machine name", where, s.Machine)
		}
		if s.Provider != "" || s.ProviderID != "" {
			add("%s: machine %q sets provider and provider_id; remove them from the service", where, s.Machine)
		}
	}
	validateStatus(add, where, s.Status, s.StatusReason, s.Until)
	validateRestart(add, where, s.Restart)
	self := e.Project + "/" + e.Env + "/" + s.Name
	seen := map[string]bool{}
	for _, dep := range s.DependsOn {
		switch {
		case !serviceRefRe.MatchString(dep):
			add("%s: depends_on %q must be project/env/service", where, dep)
		case dep == self:
			add("%s: depends_on lists the service itself", where)
		case seen[dep]:
			add("%s: depends_on %q is listed twice", where, dep)
		}
		seen[dep] = true
	}
	if s.Logs != nil {
		l := s.Logs
		if l.Unit == "" && l.ComposeProject == "" && l.ComposeService == "" {
			add("%s: logs: set unit, or compose_project and compose_service", where)
		} else if l.Unit != "" && !unitRe.MatchString(l.Unit) {
			add("%s: logs.unit %q must be a systemd unit name such as doctor.service", where, l.Unit)
		}
		if s.Deploy != nil && s.Deploy.Method == "compose" {
			add("%s: logs does not apply to a compose deploy; its compose project and service are derived", where)
		}
	}
}

// Machines returns every declared machine with the env that declares it.
func (r *Registry) Machines() []MachineRef {
	var out []MachineRef
	for _, e := range r.Envs {
		for _, m := range e.Machines {
			out = append(out, MachineRef{Machine: m, Env: e})
		}
	}
	return out
}

// MachineRef is a machine and the env that declares it.
type MachineRef struct {
	Machine *Machine
	Env     *Env
}

// Machine returns the machine with this name, or nil.
func (r *Registry) Machine(name string) *Machine {
	for _, mr := range r.Machines() {
		if mr.Machine.Name == name {
			return mr.Machine
		}
	}
	return nil
}

// link checks what only the whole registry can: machine names and provider
// resources declared once, every service's machine declared, every
// dependency a real service. A service on a machine takes the machine's
// provider and provider_id, so code keyed on those keeps working.
func (r *Registry) link() []string {
	var problems []string
	byName := map[string]MachineRef{}
	byResource := map[string]MachineRef{}
	for _, mr := range r.Machines() {
		m := mr.Machine
		if prev, ok := byName[m.Name]; ok {
			problems = append(problems, fmt.Sprintf("  machine %q is declared in both %s and %s",
				m.Name, relOrAbs(r.Root, prev.Env.SourceFile), relOrAbs(r.Root, mr.Env.SourceFile)))
			continue
		}
		byName[m.Name] = mr
		if m.ProviderID == "" {
			continue
		}
		key := resourceKey(m.Provider, m.ProviderID)
		if prev, ok := byResource[key]; ok {
			problems = append(problems, fmt.Sprintf("  machines %q and %q are both %s", prev.Machine.Name, m.Name, key))
			continue
		}
		byResource[key] = mr
	}

	services := map[string]bool{}
	jobSelectors := map[string]string{}
	for _, e := range r.Envs {
		for _, s := range e.Services {
			services[e.Project+"/"+e.Env+"/"+s.Name] = true
		}
		for _, job := range e.Jobs {
			if job.Selector == "" {
				continue
			}
			ref := e.Project + "/" + e.Env + "/" + job.Name
			if existing := jobSelectors[job.Selector]; existing != "" {
				problems = append(problems, fmt.Sprintf("  job selector %q is used by both %s and %s", job.Selector, existing, ref))
			}
			jobSelectors[job.Selector] = ref
		}
	}
	for _, e := range r.Envs {
		for _, s := range e.Services {
			ref := e.Project + "/" + e.Env + "/" + s.Name
			if s.Machine != "" {
				mr, ok := byName[s.Machine]
				if !ok {
					problems = append(problems, fmt.Sprintf("  %s: machine %q is not declared in any manifest", ref, s.Machine))
				} else if s.Provider == "" && s.ProviderID == "" {
					s.Provider, s.ProviderID = mr.Machine.Provider, mr.Machine.ProviderID
				}
			}
			for _, dep := range s.DependsOn {
				if serviceRefRe.MatchString(dep) && !services[dep] {
					problems = append(problems, fmt.Sprintf("  %s: depends_on %q is not a service in the registry", ref, dep))
				}
			}
		}
	}
	return problems
}
