package deploy

import (
	"strings"
	"testing"

	"houseparty/internal/registry"
)

func TestKamalPlan(t *testing.T) {
	svc := &registry.Service{Name: "web", Deploy: &registry.Deploy{Method: "kamal", Path: "/srv/app"}}
	p, err := Build(svc)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Join(p.Argv, " ") != "kamal deploy" || p.Dir != "/srv/app" {
		t.Fatalf("plan = %v dir=%q", p.Argv, p.Dir)
	}
}

func TestComposePlanIsRemote(t *testing.T) {
	svc := &registry.Service{Name: "web", Host: "box", Connect: registry.ConnectTailscaleSSH, Deploy: &registry.Deploy{Method: "compose", Path: "/srv/app"}}
	p, err := Build(svc)
	if err != nil {
		t.Fatal(err)
	}
	if p.Remote == nil {
		t.Fatal("compose deploy should be marked remote (runs on the box)")
	}
	if !strings.Contains(strings.Join(p.Argv, " "), "docker compose") {
		t.Fatalf("argv = %v", p.Argv)
	}
}

func TestRenderPlan(t *testing.T) {
	svc := &registry.Service{Name: "web", Deploy: &registry.Deploy{Method: "render", Service: "srv-x"}}
	p, err := Build(svc)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(strings.Join(p.Argv, " "), "srv-x") {
		t.Fatalf("argv = %v", p.Argv)
	}
}

func TestScriptRequiresCommand(t *testing.T) {
	svc := &registry.Service{Name: "web", Deploy: &registry.Deploy{Method: "script"}}
	if _, err := Build(svc); err == nil {
		t.Fatal("expected error for script method without command")
	}
}

func TestNoDeployConfig(t *testing.T) {
	if _, err := Build(&registry.Service{Name: "web"}); err == nil {
		t.Fatal("expected error when no deploy config")
	}
}

func TestUnknownMethod(t *testing.T) {
	svc := &registry.Service{Name: "web", Deploy: &registry.Deploy{Method: "magic"}}
	if _, err := Build(svc); err == nil {
		t.Fatal("expected error for unknown method")
	}
}
