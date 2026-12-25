package registry

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"gopkg.in/yaml.v3"
)

const infraLXC = `
project: infra
env: lxc
machines:
  - name: secrets-node
    class: infra
    provider: proxmox
    provider_id: "9102"
  - name: pve
    class: infra
    provider: physical
`

const coreProd = `
project: example-ops
env: prod
machines:
  - name: example-ops-prod-main
    class: internal
    provider: proxmox
    provider_id: "9130"
services:
  - name: notifications
    role: app
    machine: example-ops-prod-main
    connect: ssh
    host: 198.51.100.12
    deploy: {method: compose, path: /srv/notifications, service: notifications}
  - name: dashboard
    role: app
    machine: example-ops-prod-main
    connect: ssh
    host: 198.51.100.12
    depends_on: [example-ops/prod/notifications]
    deploy:
      method: compose
      path: /srv/dashboard
      files:
        - {src: dashboard/docker-compose.yml, dest: docker-compose.yml}
  - name: fleet-diagnostics
    role: cron
    machine: example-ops-prod-main
    connect: ssh
    host: 198.51.100.12
    deploy: {method: files, checkout: /c, path: /opt/fleet-diagnostics, paths: [fleet-diagnostics]}
  - name: verify-config
    role: cron
    machine: example-ops-prod-main
    connect: ssh
    host: 198.51.100.12
    logs: {unit: verify-config.service}
    deploy: {method: files, checkout: /c, path: /opt/verify-config, paths: [verify-config, fleet-diagnostics]}
  - name: api
    role: app
    provider: render
    provider_id: srv-1
    connect: render-ssh
    status: suspended
    status_reason: free tier ended
  - name: db
    machine: example-ops-prod-main
    connect: ssh
    host: 198.51.100.12
    logs: {compose_project: p, compose_service: s}
`

func loadMachines(t *testing.T, files map[string]string) (*Registry, error) {
	t.Helper()
	root := t.TempDir()
	for rel, body := range files {
		writeManifest(t, root, rel, body)
	}
	return Load(root)
}

func mustLoadMachines(t *testing.T) *Registry {
	t.Helper()
	reg, err := loadMachines(t, map[string]string{
		"infra/lxc.yaml":                           infraLXC,
		"example-ops/prod.yaml":                    coreProd,
		"example-ops/dashboard/docker-compose.yml": "name: ops-board\nservices:\n  dashboard: {image: x}\n",
	})
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	return reg
}

func TestMachinesOnlyManifestLoads(t *testing.T) {
	reg := mustLoadMachines(t)
	if got := len(reg.Machines()); got != 3 {
		t.Fatalf("machines = %d, want 3", got)
	}
	if m := reg.Machine("secrets-node"); m == nil || m.ProviderID != "9102" {
		t.Fatalf("secrets node = %+v", m)
	}
}

func TestEmptyManifestStillRejected(t *testing.T) {
	e := &Env{Project: "p", Env: "e"}
	if err := e.Validate(); err == nil || !strings.Contains(err.Error(), "services, machines or jobs") {
		t.Fatalf("err = %v", err)
	}
}

func TestServiceInheritsMachineProvider(t *testing.T) {
	reg := mustLoadMachines(t)
	m, err := reg.Resolve("example-ops", "prod", "notifications")
	if err != nil {
		t.Fatal(err)
	}
	if m.Service.Provider != "proxmox" || m.Service.ProviderID != "9130" {
		t.Fatalf("provider = %s/%s, want proxmox/9130", m.Service.Provider, m.Service.ProviderID)
	}
}

func TestServiceOnMachineMustNotRepeatProvider(t *testing.T) {
	e := &Env{Project: "p", Env: "e", Services: []*Service{{
		Name: "web", Connect: ConnectSSH, Host: "h", Machine: "box", ProviderID: "9130",
	}}}
	if err := e.Validate(); err == nil || !strings.Contains(err.Error(), "remove them from the service") {
		t.Fatalf("err = %v", err)
	}
}

func TestUndeclaredMachineRejected(t *testing.T) {
	_, err := loadMachines(t, map[string]string{"a/prod.yaml": `
project: a
env: prod
services:
  - {name: web, connect: ssh, host: h, machine: nowhere}
`})
	if err == nil || !strings.Contains(err.Error(), `machine "nowhere" is not declared`) {
		t.Fatalf("err = %v", err)
	}
}

func TestMachineNameUniqueAcrossRegistry(t *testing.T) {
	_, err := loadMachines(t, map[string]string{
		"infra/lxc.yaml": infraLXC,
		"other/dev.yaml": "project: other\nenv: dev\nmachines:\n  - {name: secrets-node, class: dev, provider: proxmox, provider_id: \"999\"}\n",
	})
	if err == nil || !strings.Contains(err.Error(), `machine "secrets-node" is declared in both`) {
		t.Fatalf("err = %v", err)
	}
}

func TestMachineProviderIDUnique(t *testing.T) {
	_, err := loadMachines(t, map[string]string{
		"infra/lxc.yaml": infraLXC,
		"other/dev.yaml": "project: other\nenv: dev\nmachines:\n  - {name: copy, class: dev, provider: proxmox, provider_id: \"9102\"}\n",
	})
	if err == nil || !strings.Contains(err.Error(), "are both proxmox/9102") {
		t.Fatalf("err = %v", err)
	}
}

func TestValidateMachineFields(t *testing.T) {
	cases := []struct {
		m    Machine
		want string
	}{
		{Machine{Name: "Bad_Name", Class: "dev", Provider: "proxmox", ProviderID: "1"}, "must be a host name"},
		{Machine{Name: "a", Class: "prod", Provider: "proxmox", ProviderID: "1"}, `class "prod"`},
		{Machine{Name: "a", Class: "dev", Provider: "aws", ProviderID: "1"}, `provider "aws"`},
		{Machine{Name: "a", Class: "dev", Provider: "vultr"}, "provider_id required"},
		{Machine{Class: "dev", Provider: "physical"}, "name required"},
	}
	for _, c := range cases {
		m := c.m
		e := &Env{Project: "p", Env: "e", Machines: []*Machine{&m}}
		if err := e.Validate(); err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("%+v: err = %v, want %q", c.m, err, c.want)
		}
	}
	dup := &Env{Project: "p", Env: "e", Machines: []*Machine{
		{Name: "a", Class: "dev", Provider: "physical"}, {Name: "a", Class: "dev", Provider: "physical"},
	}}
	if err := dup.Validate(); err == nil || !strings.Contains(err.Error(), "duplicate machine name") {
		t.Errorf("dup: err = %v", err)
	}
}

func TestValidateStatus(t *testing.T) {
	cases := []struct {
		status Status
		reason string
		want   string
	}{
		{"", "", ""},
		{StatusActive, "", ""},
		{StatusRetired, "box deleted", ""},
		{StatusSuspended, "", "needs a status_reason"},
		{"paused", "x", `status "paused"`},
		{"", "why", "status_reason applies only"},
	}
	for _, c := range cases {
		e := &Env{Project: "p", Env: "e", Services: []*Service{{
			Name: "web", Connect: ConnectProviderAPI, Status: c.status, StatusReason: c.reason,
		}}}
		err := e.Validate()
		if c.want == "" && err != nil {
			t.Errorf("%q/%q: unexpected %v", c.status, c.reason, err)
		}
		if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%q/%q: err = %v, want %q", c.status, c.reason, err, c.want)
		}
	}
}

func TestValidateDependsOn(t *testing.T) {
	cases := map[string]string{
		"example-ops/prod":     "must be project/env/service",
		"p/e/web":              "lists the service itself",
		"Example-Ops/prod/api": "must be project/env/service",
	}
	for dep, want := range cases {
		e := &Env{Project: "p", Env: "e", Services: []*Service{{
			Name: "web", Connect: ConnectProviderAPI, DependsOn: []string{dep},
		}}}
		if err := e.Validate(); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: err = %v, want %q", dep, err, want)
		}
	}
	e := &Env{Project: "p", Env: "e", Services: []*Service{{
		Name: "web", Connect: ConnectProviderAPI, DependsOn: []string{"a/b/c", "a/b/c"},
	}}}
	if err := e.Validate(); err == nil || !strings.Contains(err.Error(), "listed twice") {
		t.Errorf("twice: err = %v", err)
	}
}

func TestDependsOnMustResolve(t *testing.T) {
	_, err := loadMachines(t, map[string]string{"a/prod.yaml": `
project: a
env: prod
services:
  - {name: web, connect: provider-api, depends_on: [a/prod/db, a/prod/gone]}
  - {name: db, connect: provider-api}
`})
	if err == nil || !strings.Contains(err.Error(), `depends_on "a/prod/gone" is not a service`) {
		t.Fatalf("err = %v", err)
	}
	if strings.Contains(err.Error(), "a/prod/db\" is not") {
		t.Fatalf("resolvable dependency reported: %v", err)
	}
}

func TestValidateLogs(t *testing.T) {
	files := &Deploy{Method: "files", Checkout: "/c", Path: "/opt/x"}
	compose := &Deploy{Method: "compose", Path: "/srv/x"}
	cases := []struct {
		deploy *Deploy
		unit   string
		want   string
	}{
		{files, "verify-config.service", ""},
		{files, "backup@daily.timer", ""},
		{files, "", "logs: set unit, or compose_project"},
		{files, "verify-config", "must be a systemd unit name"},
		{compose, "x.service", "does not apply to a compose deploy"},
	}
	for _, c := range cases {
		e := &Env{Project: "p", Env: "e", Services: []*Service{{
			Name: "web", Connect: ConnectSSH, Host: "h", Deploy: c.deploy, Logs: &Logs{Unit: c.unit},
		}}}
		err := e.Validate()
		if c.want == "" && err != nil {
			t.Errorf("%q: unexpected %v", c.unit, err)
		}
		if c.want != "" && (err == nil || !strings.Contains(err.Error(), c.want)) {
			t.Errorf("%q: err = %v, want %q", c.unit, err, c.want)
		}
	}
}

func TestValidateRestart(t *testing.T) {
	cmd := func(c string) *Probe { return &Probe{Cmd: c} }
	drain := Restart{Drain: cmd("drain"), Ready: &Probe{URL: "http://127.0.0.1:9000/drain"}, Resume: cmd("undrain"), Wait: "10m"}
	noReady := drain
	noReady.Ready = nil
	both := drain
	both.Drain = &Probe{Cmd: "drain", URL: "http://x"}
	badWait := drain
	badWait.Wait = "soon"
	for name, c := range map[string]struct {
		restart *Restart
		ok      bool
	}{
		"left out":    {nil, true},
		"never":       {&Restart{Never: true}, true},
		"drain":       {&drain, true},
		"no ready":    {&noReady, false},
		"cmd and url": {&both, false},
		"bad wait":    {&badWait, false},
	} {
		e := &Env{Project: "p", Env: "e", Services: []*Service{{Name: "web", Connect: ConnectSSH, Host: "h", Restart: c.restart}}}
		if err := e.Validate(); (err == nil) != c.ok {
			t.Errorf("%s: err = %v", name, err)
		}
	}
}

func TestRestartReadsNeverOrADrain(t *testing.T) {
	var s struct {
		A, B *Restart
	}
	src := "a: never\nb:\n  drain: {cmd: queue drain}\n  ready: {url: http://127.0.0.1:9000/drain}\n  resume: {cmd: queue resume}\n  wait: 2m\n"
	if err := yaml.Unmarshal([]byte(src), &s); err != nil {
		t.Fatal(err)
	}
	if !s.A.Never || s.A.Drains() {
		t.Errorf("never = %+v", s.A)
	}
	if !s.B.Drains() || s.B.Drain.Cmd != "queue drain" || s.B.Ready.URL == "" || s.B.WaitOrDefault() != 2*time.Minute {
		t.Errorf("drain = %+v", s.B)
	}
	for _, bad := range []string{"a: always\n", "a: {drain: {cmd: d}, waIt: 2m}\n", "a: {drain: {comand: d}}\n"} {
		if err := yaml.Unmarshal([]byte(bad), &s); err == nil {
			t.Errorf("%q was accepted", bad)
		}
	}
	out, err := yaml.Marshal(&s)
	if err != nil || !strings.Contains(string(out), "a: never") {
		t.Errorf("marshal = %q, %v", out, err)
	}
}

func TestDerivedHelperAndLogs(t *testing.T) {
	reg := mustLoadMachines(t)
	svc := func(name string) *Service {
		m, err := reg.Resolve("example-ops", "prod", name)
		if err != nil {
			t.Fatal(err)
		}
		return m.Service
	}
	if !svc("fleet-diagnostics").Helper() {
		t.Error("fleet-diagnostics should be a helper")
	}
	if svc("verify-config").Helper() || svc("notifications").Helper() {
		t.Error("verify-config and notifications are not helpers")
	}
	cases := map[string]Logs{
		"notifications": {ComposeProject: "notifications", ComposeService: "notifications"},
		"dashboard":     {ComposeProject: "ops-board"},
		"verify-config": {Unit: "verify-config.service"},
		"api":           {},
		"db":            {ComposeProject: "p", ComposeService: "s"},
	}
	for name, want := range cases {
		if got := svc(name).LogSelectors(); got != want {
			t.Errorf("%s: logs = %+v, want %+v", name, got, want)
		}
	}
}

func TestComposeProjectNameNormalized(t *testing.T) {
	s := &Service{Deploy: &Deploy{Method: "compose", Path: "/srv/My.Stack_1"}}
	if got := s.LogSelectors().ComposeProject; got != "mystack_1" {
		t.Fatalf("project = %q", got)
	}
}

func TestListJSONShape(t *testing.T) {
	reg := mustLoadMachines(t)
	data, err := json.Marshal(reg.Envs)
	if err != nil {
		t.Fatal(err)
	}
	var envs []map[string]any
	if err := json.Unmarshal(data, &envs); err != nil {
		t.Fatal(err)
	}
	byKey := map[string]map[string]any{}
	for _, e := range envs {
		byKey[e["project"].(string)+"/"+e["env"].(string)] = e
	}

	lxc := byKey["infra/lxc"]
	if svcs, ok := lxc["services"].([]any); !ok || len(svcs) != 0 {
		t.Errorf("machine-only env services = %#v, want []", lxc["services"])
	}
	pve := lxc["machines"].([]any)[1].(map[string]any)
	wantPVE := map[string]any{"name": "pve", "class": "infra", "provider": "physical", "provider_id": "", "status": "active", "status_reason": ""}
	if !reflect.DeepEqual(pve, wantPVE) {
		t.Errorf("machine = %#v, want %#v", pve, wantPVE)
	}

	var notifications, db map[string]any
	for _, s := range byKey["example-ops/prod"]["services"].([]any) {
		switch s.(map[string]any)["name"] {
		case "notifications":
			notifications = s.(map[string]any)
		case "db":
			db = s.(map[string]any)
		}
	}
	wantDBLogs := map[string]any{"unit": "", "compose_project": "p", "compose_service": "s"}
	if !reflect.DeepEqual(db["logs"], wantDBLogs) {
		t.Errorf("db logs = %#v, want %#v", db["logs"], wantDBLogs)
	}
	want := map[string]any{
		"machine":       "example-ops-prod-main",
		"helper":        false,
		"status":        "active",
		"status_reason": "",
		"depends_on":    []any{},
		"logs":          map[string]any{"unit": "", "compose_project": "notifications", "compose_service": "notifications"},
		"provider":      "proxmox",
		"provider_id":   "9130",
	}
	for k, v := range want {
		if !reflect.DeepEqual(notifications[k], v) {
			t.Errorf("notifications[%q] = %#v, want %#v", k, notifications[k], v)
		}
	}

	empty, err := json.Marshal(&Env{Project: "p", Env: "e"})
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(empty), `"machines":[]`) || !strings.Contains(string(empty), `"services":[]`) {
		t.Errorf("empty env JSON = %s", empty)
	}
}

func TestOwnershipClaimsMachines(t *testing.T) {
	reg := mustLoadMachines(t)
	o := Own(reg.Envs)
	if ref, ok := o.Resource("proxmox", "9102"); !ok || ref.String() != "infra/lxc" {
		t.Errorf("secrets node resource = %v %v", ref, ok)
	}
	if ref, ok := o.Resource("proxmox", "9130"); !ok || ref.Service == "" {
		t.Errorf("core resource should stay claimed by a service, got %v %v", ref, ok)
	}
	if _, ok := o.Host("secrets-node.tailnet.example.net"); !ok {
		t.Error("machine name should claim its tailnet host")
	}
}
