package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/stack"
	"gopkg.in/yaml.v3"
)

func devboxEnv(t *testing.T, project, env, host string) *registry.Env {
	t.Helper()
	st, err := stack.Load("devbox", "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := st.Render(stack.Vars{Project: project, Env: env, Hostname: host})
	if err != nil {
		t.Fatal(err)
	}
	return r.Env
}

func worker(n, id string) registry.Machine {
	return registry.Machine{Name: "fixture-worker-" + n + "-dev-machine", Class: "dev", Provider: "proxmox", ProviderID: id}
}

func parseEnv(t *testing.T, data []byte) registry.Env {
	t.Helper()
	var e registry.Env
	if err := yaml.Unmarshal(data, &e); err != nil {
		t.Fatalf("%v\n%s", err, data)
	}
	return e
}

// recordWorker records worker n with this id into example-pool/dev.yaml under
// root, as doProvision does once the provider returns an id.
func recordWorker(t *testing.T, root, n, id string) {
	t.Helper()
	host := "fixture-worker-" + n + "-dev-machine"
	path := filepath.Join(root, "example-pool", "dev.yaml")
	a := provisionArgs{
		host: host, manifestPath: path, registryPath: root,
		declare: func(id string) ([]byte, error) {
			return declareMachine(path, devboxEnv(t, "example-pool", "dev", host), worker(n, id), false)
		},
	}
	var out bytes.Buffer
	if err := recordMachine(&Context{Out: &out, Err: &out}, a, "proxmox", id); err != nil {
		t.Fatal(err)
	}
	if strings.Contains(out.String(), "does not validate") {
		t.Fatalf("registry invalid after recording %s:\n%s", host, out.String())
	}
}

func TestRecordMachineBuildsAPoolInOneManifest(t *testing.T) {
	root := t.TempDir()
	recordWorker(t, root, "1", "9140")
	recordWorker(t, root, "2", "9141")

	reg, err := registry.Load(root)
	if err != nil {
		t.Fatal(err)
	}
	e := reg.EnvsOf("example-pool")[0]
	if len(e.Machines) != 2 || e.Machines[0].Name != "fixture-worker-1-dev-machine" || e.Machines[1].ProviderID != "9141" {
		t.Fatalf("machines = %+v", e.Machines)
	}
	for i, s := range e.Services {
		want := e.Machines[i].Name
		if s.Name != want || s.Machine != want || s.Role != registry.RoleMachine {
			t.Errorf("service %d = %s on %s (%s), want %s on itself", i, s.Name, s.Machine, s.Role, want)
		}
		// Taken from the machine by the loader, not written on the service.
		if s.ProviderID != e.Machines[i].ProviderID {
			t.Errorf("service %s provider_id = %q", s.Name, s.ProviderID)
		}
	}
	raw, _ := os.ReadFile(filepath.Join(root, "example-pool", "dev.yaml"))
	if strings.Contains(string(raw), "provider: proxmox\n    connect") || strings.Count(string(raw), "provider_id") != 2 {
		t.Errorf("services must not carry provider or provider_id:\n%s", raw)
	}
}

const commentedManifest = `# Managed by houseparty. Secrets are pointers, never values.
#
# The pool of identical workers.
project: example-pool
env: dev

machines:
  - name: fixture-worker-1-dev-machine
    class: dev
    provider: proxmox
    provider_id: "9140"

# One service per worker, so join can name it.
services:
  - name: fixture-worker-1-dev-machine
    machine: fixture-worker-1-dev-machine
    role: machine
    connect: tailscale-ssh
    host: fixture-worker-1-dev-machine

  # A comment on an item.
  - name: db
    role: postgres
    provider: local
    connect: provider-api
    host: localhost
`

func TestDeclareMachineKeepsTheFileAndAppends(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dev.yaml")
	if err := os.WriteFile(path, []byte(commentedManifest), 0o644); err != nil {
		t.Fatal(err)
	}
	out, err := declareMachine(path, devboxEnv(t, "example-pool", "dev", "fixture-worker-2-dev-machine"), worker("2", "9141"), false)
	if err != nil {
		t.Fatal(err)
	}
	// Every original line is still there, in order: the edit only adds.
	got := strings.Split(string(out), "\n")
	i := 0
	for _, line := range strings.Split(commentedManifest, "\n") {
		for i < len(got) && got[i] != line {
			i++
		}
		if i == len(got) {
			t.Fatalf("line %q lost or reordered:\n%s", line, out)
		}
		i++
	}
	e := parseEnv(t, out)
	if len(e.Machines) != 2 || e.Machines[1].Name != "fixture-worker-2-dev-machine" || e.Machines[1].ProviderID != "9141" {
		t.Fatalf("machines = %+v", e.Machines)
	}
	if len(e.Services) != 3 || e.Services[2].Name != "fixture-worker-2-dev-machine" || e.Services[2].Machine != "fixture-worker-2-dev-machine" {
		t.Fatalf("services:\n%s", out)
	}
	// The new machine sits in the machines list, above the services comment.
	if strings.Index(string(out), "fixture-worker-2-dev-machine") > strings.Index(string(out), "# One service per worker") {
		t.Fatalf("machine appended in the wrong place:\n%s", out)
	}
	// Items in services are separated by blank lines, so the new one is too.
	if !strings.Contains(string(out), "    host: localhost\n\n  - name: fixture-worker-2-dev-machine") {
		t.Fatalf("new service not laid out like the others:\n%s", out)
	}
}

func TestDeclareMachineAddsAMissingMachinesList(t *testing.T) {
	const src = `project: globex
env: dev

# The app.
services:
  - name: api
    role: app
    provider: local
    connect: provider-api
    host: localhost
`
	path := filepath.Join(t.TempDir(), "dev.yaml")
	if err := os.WriteFile(path, []byte(src), 0o644); err != nil {
		t.Fatal(err)
	}
	m := registry.Machine{Name: "globex-dev-machine", Class: "dev", Provider: "proxmox", ProviderID: "9125"}
	out, err := declareMachine(path, devboxEnv(t, "globex", "dev", m.Name), m, false)
	if err != nil {
		t.Fatal(err)
	}
	want := "env: dev\n\nmachines:\n  - name: globex-dev-machine\n    class: dev\n    provider: proxmox\n    provider_id: \"9125\"\n\n# The app.\nservices:\n"
	if !strings.Contains(string(out), want) {
		t.Fatalf("got:\n%s", out)
	}
}

func TestDeclareMachineRefusesANameTwice(t *testing.T) {
	path := filepath.Join(t.TempDir(), "dev.yaml")
	if err := os.WriteFile(path, []byte(commentedManifest), 0o644); err != nil {
		t.Fatal(err)
	}
	_, err := declareMachine(path, devboxEnv(t, "example-pool", "dev", "fixture-worker-1-dev-machine"), worker("1", "9150"), false)
	if err == nil || !strings.Contains(err.Error(), "already declared") {
		t.Fatalf("err = %v", err)
	}
}

func TestValidateStillRejectsAProviderIDTwice(t *testing.T) {
	root := t.TempDir()
	recordWorker(t, root, "1", "9140")
	path := filepath.Join(root, "example-pool", "dev.yaml")
	out, err := declareMachine(path, devboxEnv(t, "example-pool", "dev", "fixture-worker-2-dev-machine"), worker("2", "9140"), false)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, out, 0o644); err != nil {
		t.Fatal(err)
	}
	if _, err := registry.Load(root); err == nil || !strings.Contains(err.Error(), "proxmox") {
		t.Fatalf("load err = %v", err)
	}
}

func initCtx(t *testing.T, root string) (*Context, *bytes.Buffer) {
	var out bytes.Buffer
	return &Context{Cfg: &config.Config{RegistryPath: root}, Out: &out, Err: &out, DryRun: true}, &out
}

func initWorker(ctx *Context, host string, extra ...string) error {
	args := append([]string{"example-pool", "dev", "--stack", "devbox", "--provision", "proxmox",
		"--template", "vm-template-v2", "--host", host, "--out", filepath.Join(ctx.Cfg.RegistryPath, ".out")}, extra...)
	return runInit(ctx, args)
}

func TestInitDryRunShowsTheMachineAndWritesNothing(t *testing.T) {
	root := t.TempDir()
	ctx, out := initCtx(t, root)
	if err := initWorker(ctx, "fixture-worker-1-dev-machine"); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out.String(), "would write example-pool/dev.yaml:") ||
		!strings.Contains(out.String(), `provider_id: <proxmox id>`) {
		t.Fatalf("output:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(root, "example-pool", "dev.yaml")); !os.IsNotExist(err) {
		t.Fatalf("a dry run wrote the manifest (stat err %v)", err)
	}
}

func TestInitRefusesAHostDeclaredElsewhere(t *testing.T) {
	root := t.TempDir()
	recordWorker(t, root, "1", "9140")
	ctx, _ := initCtx(t, root)
	err := initWorker(ctx, "fixture-worker-1-dev-machine")
	if err == nil || !strings.Contains(err.Error(), "already declared in example-pool/dev.yaml") {
		t.Fatalf("err = %v", err)
	}
}

func TestInitRefusesAnUnknownClassBeforeProvisioning(t *testing.T) {
	ctx, _ := initCtx(t, t.TempDir())
	err := initWorker(ctx, "fixture-worker-1-dev-machine", "--class", "pets")
	if err == nil || !strings.Contains(err.Error(), "class") {
		t.Fatalf("err = %v", err)
	}
}
