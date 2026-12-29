package registry

import (
	"bytes"
	"crypto/rand"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"reflect"

	"gopkg.in/yaml.v3"
)

// Registration reports the services added to a manifest and the requested
// names that were already present.
type Registration struct {
	Path     string
	Created  bool
	Added    []string
	Existing []string
}

// AddServices adds new service names without replacing existing entries.
// Each manifest is validated and committed as a single write.
func AddServices(rootPath, project, env string, services ...*Service) (Registration, error) {
	seen := map[string]bool{}
	for _, svc := range services {
		if svc == nil || !nameRe.MatchString(svc.Name) {
			return Registration{}, fmt.Errorf("service name must be lowercase alphanumeric/hyphen")
		}
		if seen[svc.Name] {
			return Registration{}, fmt.Errorf("service %q was requested more than once", svc.Name)
		}
		seen[svc.Name] = true
	}

	result := Registration{Path: filepath.Join(rootPath, project, env+".yaml")}
	if len(services) == 0 {
		return result, nil
	}
	err := writeRegistration(rootPath, project, env, func(current *Env, before []byte) ([]byte, error) {
		var added []*Service
		for _, svc := range services {
			if current.Find(svc.Name) != nil {
				result.Existing = append(result.Existing, svc.Name)
			} else {
				added = append(added, svc)
			}
		}
		if len(added) == 0 {
			return nil, nil
		}
		after, err := addToManifest(current, before, added)
		if err != nil {
			return nil, err
		}
		result.Created = before == nil
		for _, svc := range added {
			result.Added = append(result.Added, svc.Name)
		}
		return after, nil
	})
	if err != nil {
		return Registration{}, fmt.Errorf("%s: %w", result.Path, err)
	}
	return result, nil
}

// CreateManifest installs a complete manifest when the environment is absent.
func CreateManifest(rootPath, project, env string, data []byte) error {
	return writeRegistration(rootPath, project, env, func(current *Env, before []byte) ([]byte, error) {
		if before != nil {
			return nil, fmt.Errorf("manifest %s already exists. Edit and review its YAML directly", current.SourceFile)
		}
		candidate, err := decodeManifest(data, current.SourceFile)
		if err != nil {
			return nil, err
		}
		if candidate.Project != project || candidate.Env != env {
			return nil, fmt.Errorf("manifest declares %s, expected %s/%s", candidate.Key(), project, env)
		}
		return data, nil
	})
}

func writeRegistration(rootPath, project, env string, change func(*Env, []byte) ([]byte, error)) error {
	if !nameRe.MatchString(project) || !nameRe.MatchString(env) {
		return fmt.Errorf("project and env must be lowercase alphanumeric/hyphen")
	}
	if project == "ops" || project == "tests" {
		return fmt.Errorf("project directory %q is reserved by the registry loader", project)
	}
	name := env + ".yaml"
	path := filepath.Join(rootPath, project, name)
	if err := os.MkdirAll(rootPath, 0o755); err != nil {
		return err
	}
	root, err := os.OpenRoot(rootPath)
	if err != nil {
		return err
	}
	defer root.Close()
	if err := checkRegistrationDir(root, os.Lstat, rootPath); err != nil {
		return err
	}
	if err := root.Mkdir(project, 0o755); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	dir, err := root.OpenRoot(project)
	if err != nil {
		return err
	}
	defer dir.Close()
	if err := checkRegistrationDir(dir, root.Lstat, project); err != nil {
		return err
	}

	lockName := "." + name + ".lock"
	lock, err := dir.OpenFile(lockName, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
	if errors.Is(err, os.ErrExist) {
		return fmt.Errorf("manifest has a registration lock at %s", filepath.Join(rootPath, project, lockName))
	}
	if err != nil {
		return err
	}
	defer dir.Remove(lockName)
	if err := lock.Close(); err != nil {
		return err
	}

	before, snapshot, err := readRegistrationFile(dir, name)
	if err != nil {
		return err
	}
	current := &Env{Project: project, Env: env, SourceFile: path}
	if snapshot != nil {
		current, err = decodeManifest(before, path)
		if err != nil {
			return err
		}
		if current.Project != project || current.Env != env {
			return fmt.Errorf("manifest declares %s, expected %s/%s", current.Key(), project, env)
		}
	}
	after, err := change(current, before)
	if err != nil || after == nil {
		return err
	}

	temp, err := stageRegistration(dir, after, snapshot)
	if err != nil {
		return err
	}
	defer dir.Remove(temp)
	reg, loadErr := Load(rootPath)
	if reg != nil {
		for _, manifest := range reg.Envs {
			if manifest.Key() == current.Key() && filepath.Clean(manifest.SourceFile) != path {
				return fmt.Errorf("%s already declares %s. Edit and review the YAML directly", manifest.SourceFile, current.Key())
			}
		}
	}
	if loadErr != nil {
		return loadErr
	}
	if err := checkRegistrationDir(root, os.Lstat, rootPath); err != nil {
		return err
	}
	if err := checkRegistrationDir(dir, root.Lstat, project); err != nil {
		return err
	}
	return commitRegistration(dir, name, temp, before, snapshot)
}

func commitRegistration(dir *os.Root, name, temp string, before []byte, snapshot os.FileInfo) error {
	now, latest, err := readRegistrationFile(dir, name)
	if err != nil {
		return err
	}
	if !sameRegistrationFile(snapshot, latest) || !bytes.Equal(before, now) {
		return fmt.Errorf("manifest changed during registration. Review it and retry")
	}
	if snapshot == nil {
		// A new manifest must not replace a file created since the check.
		return dir.Link(temp, name)
	}
	return dir.Rename(temp, name)
}

func addToManifest(current *Env, before []byte, added []*Service) ([]byte, error) {
	const header = "# Managed by houseparty. Secrets are pointers, never values.\n"
	var out bytes.Buffer
	enc := yaml.NewEncoder(&out)
	enc.SetIndent(2)
	if before == nil {
		out.WriteString(header)
		current.Services = added
		if err := enc.Encode(current); err != nil {
			return nil, err
		}
	} else {
		var doc yaml.Node
		if err := yaml.Unmarshal(before, &doc); err != nil {
			return nil, err
		}
		mapping := doc.Content[0]
		var seq *yaml.Node
		for i := 0; i < len(mapping.Content); i += 2 {
			if mapping.Content[i].Value == "services" {
				seq = mapping.Content[i+1]
				break
			}
		}
		if seq == nil && len(current.Services) == 0 {
			seq = &yaml.Node{Kind: yaml.SequenceNode, Tag: "!!seq"}
			mapping.Content = append(mapping.Content, &yaml.Node{Kind: yaml.ScalarNode, Tag: "!!str", Value: "services"}, seq)
		}
		if seq != nil && seq.ShortTag() == "!!null" {
			seq.Kind, seq.Tag, seq.Value = yaml.SequenceNode, "!!seq", ""
		}
		if seq == nil || seq.Kind != yaml.SequenceNode {
			return nil, fmt.Errorf("services must be an explicit YAML sequence. Edit and review the manifest directly")
		}
		for _, svc := range added {
			var item yaml.Node
			if err := item.Encode(svc); err != nil {
				return nil, err
			}
			seq.Content = append(seq.Content, &item)
		}
		if err := enc.Encode(&doc); err != nil {
			return nil, err
		}
	}
	if err := enc.Close(); err != nil {
		return nil, err
	}
	next, err := decodeManifest(out.Bytes(), current.SourceFile)
	if err != nil {
		return nil, err
	}
	if before != nil {
		if len(next.Services) != len(current.Services)+len(added) {
			return nil, fmt.Errorf("registration could change existing services. Edit and review the YAML directly")
		}
		next.Services = next.Services[:len(current.Services)]
		if len(next.Services) == 0 {
			next.Services = current.Services
		}
		if !reflect.DeepEqual(current, next) {
			return nil, fmt.Errorf("registration could change existing configuration. Edit and review the YAML directly")
		}
	}
	return out.Bytes(), nil
}

func checkRegistrationDir(dir *os.Root, lstat func(string) (os.FileInfo, error), name string) error {
	pathInfo, err := lstat(name)
	if err != nil {
		return err
	}
	opened, err := dir.Stat(".")
	if err != nil {
		return err
	}
	if !pathInfo.IsDir() || !os.SameFile(pathInfo, opened) {
		return fmt.Errorf("directory %s changed or is a symlink", name)
	}
	return nil
}

func readRegistrationFile(dir *os.Root, name string) ([]byte, os.FileInfo, error) {
	info, err := dir.Lstat(name)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, nil, fmt.Errorf("manifest %s is not a regular file", name)
	}
	f, err := dir.Open(name)
	if err != nil {
		return nil, nil, err
	}
	defer f.Close()
	opened, err := f.Stat()
	if err != nil {
		return nil, nil, err
	}
	if !sameRegistrationFile(info, opened) {
		return nil, nil, fmt.Errorf("manifest %s changed during registration. Review it and retry", name)
	}
	data, err := io.ReadAll(f)
	if err != nil {
		return nil, nil, err
	}
	latest, err := dir.Lstat(name)
	if err != nil {
		return nil, nil, err
	}
	if !sameRegistrationFile(info, latest) {
		return nil, nil, fmt.Errorf("manifest %s changed during registration. Review it and retry", name)
	}
	return data, info, nil
}

func sameRegistrationFile(a, b os.FileInfo) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return os.SameFile(a, b) && a.Mode() == b.Mode() && a.Size() == b.Size() && a.ModTime().Equal(b.ModTime())
}

func stageRegistration(dir *os.Root, data []byte, original os.FileInfo) (string, error) {
	temp := ".register-" + rand.Text()
	mode := os.FileMode(0o644)
	if original != nil {
		mode = 0o600
	}
	f, err := dir.OpenFile(temp, os.O_CREATE|os.O_EXCL|os.O_WRONLY, mode)
	if err != nil {
		return "", err
	}
	if _, err = f.Write(data); err == nil && original != nil {
		err = f.Chmod(original.Mode().Perm())
	}
	if err == nil {
		err = f.Sync()
	}
	if err = errors.Join(err, f.Close()); err != nil {
		dir.Remove(temp)
		return "", err
	}
	return temp, nil
}
