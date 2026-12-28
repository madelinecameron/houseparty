package cli

import (
	"bytes"
	"fmt"
	"os"
	"strings"

	"github.com/madelinecameron/houseparty/internal/registry"
	"gopkg.in/yaml.v3"
)

// declareMachine returns the manifest at path with machine m declared in its
// machines: list. Services that run on the box name it with machine: and drop
// their own provider and provider_id. A machine service is named after the
// host, so several identical machines can share one manifest.
//
// A missing manifest, or any manifest when overwrite is set, is scaffolded
// from the rendered env. An existing one is edited as text: the machine and,
// for a machine stack, its machine service are appended, and the rest of the
// file, comments and blank lines included, is left as it was.
func declareMachine(path string, scaffold *registry.Env, m registry.Machine, overwrite bool) ([]byte, error) {
	var services []*registry.Service
	for _, s := range scaffold.Services {
		svc := *s
		svc.Machine, svc.Provider, svc.ProviderID = m.Name, "", ""
		if svc.Role == registry.RoleMachine {
			svc.Name = m.Name
		}
		services = append(services, &svc)
	}

	data, err := os.ReadFile(path)
	var out []byte
	switch {
	case overwrite || os.IsNotExist(err):
		e := *scaffold
		e.Machines = []*registry.Machine{&m}
		e.Services = services
		out, err = marshalEnv(&e)
	case err != nil:
		return nil, err
	default:
		out, err = appendMachine(data, m, services)
	}
	if err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}

	var e registry.Env
	if err := yaml.Unmarshal(out, &e); err != nil {
		return nil, fmt.Errorf("%s: the edited manifest does not parse: %w", path, err)
	}
	if err := e.Validate(); err != nil {
		return nil, fmt.Errorf("%s: the edited manifest is invalid: %w", path, err)
	}
	return out, nil
}

// appendMachine adds m and the machine services among services to an
// existing manifest. Services that are not machine services are already in
// the manifest or belong to the operator, so they are left alone.
func appendMachine(data []byte, m registry.Machine, services []*registry.Service) ([]byte, error) {
	var existing registry.Env
	if err := yaml.Unmarshal(data, &existing); err != nil {
		return nil, err
	}
	for _, have := range existing.Machines {
		if have.Name == m.Name {
			return nil, fmt.Errorf("machine %q is already declared", m.Name)
		}
	}
	out, err := appendToList(data, "machines", "services", []*registry.Machine{&m})
	if err != nil {
		return nil, err
	}
	var add []*registry.Service
	for _, s := range services {
		if s.Role == registry.RoleMachine {
			add = append(add, s)
		}
	}
	if len(add) == 0 {
		return out, nil
	}
	return appendToList(out, "services", "", add)
}

// appendToList appends items to the block list under the top-level key. When
// the key is missing, the list is added just above the key named before (and
// the comment over it), or at the end of the file.
func appendToList(src []byte, key, before string, items any) ([]byte, error) {
	if len(src) > 0 && src[len(src)-1] != '\n' {
		src = append(src, '\n')
	}
	var doc yaml.Node
	if err := yaml.Unmarshal(src, &doc); err != nil {
		return nil, err
	}
	if len(doc.Content) != 1 || doc.Content[0].Kind != yaml.MappingNode {
		return nil, fmt.Errorf("not a manifest: the top level is not a mapping")
	}
	root := doc.Content[0]
	var itemText bytes.Buffer
	enc := yaml.NewEncoder(&itemText)
	enc.SetIndent(2)
	if err := enc.Encode(items); err != nil {
		return nil, err
	}
	lines := strings.SplitAfter(string(src), "\n")
	lines = lines[:len(lines)-1] // the empty string after the final newline

	keyAt, beforeAt := -1, -1
	for i := 0; i+1 < len(root.Content); i += 2 {
		switch root.Content[i].Value {
		case key:
			keyAt = i
		case before:
			beforeAt = i
		}
	}

	var at int
	var insert string
	if keyAt >= 0 {
		list := root.Content[keyAt+1]
		if list.Kind != yaml.SequenceNode || list.Style&yaml.FlowStyle != 0 || len(list.Content) == 0 {
			return nil, fmt.Errorf("%s: is not a block list; add the entry by hand", key)
		}
		// A block mapping item's column is that of its first key, two past
		// the dash.
		pad := strings.Repeat(" ", max(list.Content[0].Column-3, 0))
		insert = indentLines(itemText.String(), pad)
		if len(list.Content) > 1 && hasBlank(lines[list.Content[0].Line:list.Content[1].Line-1]) {
			insert = "\n" + insert
		}
		at = len(lines)
		if keyAt+2 < len(root.Content) {
			at = root.Content[keyAt+2].Line - 1
		}
		at = skipBack(lines, at, func(l string) bool {
			return strings.TrimSpace(l) == "" || strings.HasPrefix(l, "#")
		})
	} else {
		insert = key + ":\n" + indentLines(itemText.String(), "  ")
		if beforeAt >= 0 {
			at = skipBack(lines, root.Content[beforeAt].Line-1, func(l string) bool {
				return strings.HasPrefix(l, "#")
			})
			insert += "\n"
		} else {
			at = len(lines)
			insert = "\n" + insert
		}
	}

	out := strings.Join(lines[:at], "") + insert + strings.Join(lines[at:], "")
	return []byte(out), nil
}

// skipBack moves at up past the lines just above it that match.
func skipBack(lines []string, at int, match func(string) bool) int {
	for at > 0 && match(lines[at-1]) {
		at--
	}
	return at
}

// hasBlank reports whether any of lines is blank: whether the items of a list
// are set apart by blank lines.
func hasBlank(lines []string) bool {
	for _, l := range lines {
		if strings.TrimSpace(l) == "" {
			return true
		}
	}
	return false
}

func indentLines(s, pad string) string {
	var b strings.Builder
	for _, l := range strings.SplitAfter(s, "\n") {
		if strings.TrimSpace(l) != "" {
			b.WriteString(pad)
		}
		b.WriteString(l)
	}
	return b.String()
}

// machineDeclared names the manifest that already declares a machine called
// name, or returns "" when none does or the registry does not exist yet.
func machineDeclared(root, name string) (string, error) {
	if _, err := os.Stat(root); os.IsNotExist(err) {
		return "", nil
	}
	reg, err := registry.Load(root)
	if err != nil {
		return "", fmt.Errorf("the registry must load before a machine is added to it: %w", err)
	}
	for _, mr := range reg.Machines() {
		if mr.Machine.Name == name {
			return relPath(root, mr.Env.SourceFile), nil
		}
	}
	return "", nil
}
