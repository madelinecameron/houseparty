package registry

import (
	"bytes"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

const registrationFixture = `# Reviewed inventory
project: acme
env: prod
services:
  # The production API
  - name: api
    role: app
    connect: ssh
    host: api-fixture # Keep this address
    deploy:
      method: compose
      path: /srv/acme
      service: api
    health: {http: "http://api-fixture/healthz"}
    source:
      repo: https://github.com/example/acme
      revision_from: file
      revision_path: /srv/acme/revision
    secrets: {APP_KEY: "op://example/acme/key"}
# End of reviewed inventory
`

func registrationService(name string) *Service {
	return &Service{Name: name, Role: RoleApp, Connect: ConnectSSH, Host: "new-fixture"}
}

func registrationManifest(t *testing.T, data string) (root, path string) {
	t.Helper()
	root = t.TempDir()
	path = filepath.Join(root, "acme", "prod.yaml")
	if err := os.Mkdir(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(data), 0o600); err != nil {
		t.Fatal(err)
	}
	return root, path
}

func TestAddServicesPreservesExistingConfiguration(t *testing.T) {
	root, path := registrationManifest(t, registrationFixture)
	before, err := loadFile(path)
	if err != nil {
		t.Fatal(err)
	}

	result, err := AddServices(root, "acme", "prod", registrationService("api"))
	if err != nil || !reflect.DeepEqual(result.Existing, []string{"api"}) || len(result.Added) != 0 {
		t.Fatalf("duplicate registration returned %+v, %v", result, err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, []byte(registrationFixture)) {
		t.Fatalf("duplicate registration changed manifest: %v", err)
	}

	result, err = AddServices(root, "acme", "prod", registrationService("worker"))
	if err != nil || !reflect.DeepEqual(result.Added, []string{"worker"}) || result.Created {
		t.Fatalf("appending a service returned %+v, %v", result, err)
	}
	data, err = os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	for _, comment := range []string{"# Reviewed inventory", "# The production API", "# Keep this address", "# End of reviewed inventory"} {
		if !bytes.Contains(data, []byte(comment)) {
			t.Errorf("manifest lost comment %q", comment)
		}
	}
	after, err := loadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(before.Find("api"), after.Find("api")) || after.Find("worker") == nil {
		t.Fatalf("existing API changed or worker missing: %s", data)
	}
	info, err := os.Stat(path)
	if err != nil {
		t.Fatal(err)
	}
	if got := info.Mode().Perm(); got != 0o600 {
		t.Errorf("manifest mode = %o, want 600", got)
	}
}

func TestAddServicesRejectsInvalidManifest(t *testing.T) {
	cases := map[string]struct {
		data string
		want string
	}{
		"unknown field":         {registrationFixture + "ownre: acme\n", "field ownre not found"},
		"second document":       {registrationFixture + "---\nproject: other\n", "single YAML document"},
		"empty second document": {registrationFixture + "---\n", "single YAML document"},
		"null service":          {"project: acme\nenv: prod\nservices: [null]\n", "service required"},
		"wrong identity":        {strings.Replace(registrationFixture, "env: prod", "env: dev", 1), "expected acme/prod"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			root, path := registrationManifest(t, tc.data)
			if _, err := AddServices(root, "acme", "prod", registrationService("worker")); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("error = %v, want %q", err, tc.want)
			}
			got, err := os.ReadFile(path)
			if err != nil || string(got) != tc.data {
				t.Fatalf("changed invalid manifest: %v", err)
			}
		})
	}
}

func TestAddServicesRejectsUnsafeTargets(t *testing.T) {
	t.Run("project traversal", func(t *testing.T) {
		if _, err := AddServices(t.TempDir(), "../acme", "prod", registrationService("worker")); err == nil {
			t.Fatal("registration accepted traversal")
		}
	})
	t.Run("symlink to project directory", func(t *testing.T) {
		outside, path := registrationManifest(t, registrationFixture)
		root := t.TempDir()
		if err := os.Symlink(filepath.Join(outside, "acme"), filepath.Join(root, "acme")); err != nil {
			t.Fatal(err)
		}
		if _, err := AddServices(root, "acme", "prod", registrationService("worker")); err == nil {
			t.Fatal("registration accepted symlink directory")
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != registrationFixture {
			t.Fatalf("symlink destination changed: %v", err)
		}
	})
	t.Run("symlink to another manifest in the registry", func(t *testing.T) {
		root, path := registrationManifest(t, registrationFixture)
		other := filepath.Join(filepath.Dir(path), "dev.yaml")
		if err := os.Rename(path, other); err != nil {
			t.Fatal(err)
		}
		if err := os.Symlink("dev.yaml", path); err != nil {
			t.Fatal(err)
		}
		if _, err := AddServices(root, "acme", "prod", registrationService("worker")); err == nil {
			t.Fatal("registration accepted a symlink manifest")
		}
		got, err := os.ReadFile(other)
		if err != nil || string(got) != registrationFixture {
			t.Fatalf("symlink destination changed: %v", err)
		}
	})
	t.Run("concurrent registration", func(t *testing.T) {
		root, path := registrationManifest(t, registrationFixture)
		lock := filepath.Join(filepath.Dir(path), ".prod.yaml.lock")
		if err := os.WriteFile(lock, nil, 0o600); err != nil {
			t.Fatal(err)
		}
		if _, err := AddServices(root, "acme", "prod", registrationService("worker")); err == nil || !strings.Contains(err.Error(), "registration lock") {
			t.Fatalf("locked registration returned %v", err)
		}
		got, err := os.ReadFile(path)
		if err != nil || string(got) != registrationFixture {
			t.Fatalf("locked manifest changed: %v", err)
		}
	})
}

func TestRegistrationRefusesNoncanonicalManifest(t *testing.T) {
	root, path := registrationManifest(t, registrationFixture)
	alternate := filepath.Join(root, "acme", "services.yml")
	if err := os.Rename(path, alternate); err != nil {
		t.Fatal(err)
	}
	if _, err := AddServices(root, "acme", "prod", registrationService("worker")); err == nil || !strings.Contains(err.Error(), alternate) {
		t.Fatalf("append with a noncanonical manifest returned %v", err)
	}
	if err := CreateManifest(root, "acme", "prod", []byte(registrationFixture)); err == nil || !strings.Contains(err.Error(), alternate) {
		t.Fatalf("create with a noncanonical manifest returned %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("canonical manifest was created: %v", err)
	}
}

func TestRegistrationRefusesIncompleteRegistry(t *testing.T) {
	root, path := registrationManifest(t, registrationFixture)
	if err := os.WriteFile(filepath.Join(root, "other.yaml"), []byte("unknown: value\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := AddServices(root, "acme", "prod", registrationService("worker")); err == nil || !strings.Contains(err.Error(), "other.yaml") {
		t.Fatalf("registration with an invalid registry returned %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || string(data) != registrationFixture {
		t.Fatalf("manifest changed despite a registry load error: %v", err)
	}
}

func TestCreateManifestIsCreateOnly(t *testing.T) {
	root := filepath.Join(t.TempDir(), "new-registry")
	if err := CreateManifest(root, "acme", "dev", []byte(registrationFixture)); err == nil || !strings.Contains(err.Error(), "expected acme/dev") {
		t.Fatalf("creation with mismatched identity returned %v", err)
	}
	if err := CreateManifest(root, "acme", "prod", []byte(registrationFixture)); err != nil {
		t.Fatal(err)
	}
	changed := strings.Replace(registrationFixture, "host: api-fixture", "host: another-fixture", 1)
	if err := CreateManifest(root, "acme", "prod", []byte(changed)); err == nil || !strings.Contains(err.Error(), "already exists") {
		t.Fatalf("create over an existing manifest returned %v", err)
	}
	data, err := os.ReadFile(filepath.Join(root, "acme", "prod.yaml"))
	if err != nil || string(data) != registrationFixture {
		t.Fatalf("existing manifest changed: %v", err)
	}
}

func TestRegistrationRefusesConcurrentEdit(t *testing.T) {
	root, path := registrationManifest(t, registrationFixture)
	editorData := []byte(registrationFixture + "# Another edit\n")
	err := writeRegistration(root, "acme", "prod", func(current *Env, before []byte) ([]byte, error) {
		after, err := addToManifest(current, before, []*Service{registrationService("worker")})
		if err != nil {
			return nil, err
		}
		// Simulate an editor saving after registration has read the manifest.
		if err := os.WriteFile(path, editorData, 0o600); err != nil {
			return nil, err
		}
		return after, nil
	})
	if err == nil || !strings.Contains(err.Error(), "changed during registration") {
		t.Fatalf("registration during an edit returned %v", err)
	}
	data, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(data, editorData) {
		t.Fatalf("concurrent edit lost: %v", err)
	}
}

func TestLoadRejectsTrailingYAMLDocument(t *testing.T) {
	root, _ := registrationManifest(t, registrationFixture+"---\n")
	if _, err := Load(root); err == nil || !strings.Contains(err.Error(), "single YAML document") {
		t.Fatalf("registry load with trailing YAML document returned %v", err)
	}
}
