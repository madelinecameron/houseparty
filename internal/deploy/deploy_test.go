package deploy

import (
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/registry"
)

func TestKamalIsGone(t *testing.T) {
	svc := &registry.Service{Name: "web", Deploy: &registry.Deploy{Method: "kamal", Path: "/srv/app"}}
	if _, err := Build(svc); err == nil {
		t.Fatal("kamal was removed; it should now be an unknown method")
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
	// No deploy.service means the whole compose file, not a named container.
	if strings.Contains(strings.Join(p.Argv, " "), "up -d ") {
		t.Fatalf("expected an untargeted up -d, got %v", p.Argv)
	}
}

func TestComposePlanTargetsNamedService(t *testing.T) {
	svc := &registry.Service{
		Name: "db", Host: "box", Connect: registry.ConnectTailscaleSSH,
		Deploy: &registry.Deploy{Method: "compose", Path: "/srv/app", Service: "db"},
	}
	p, err := Build(svc)
	if err != nil {
		t.Fatal(err)
	}
	got := strings.Join(p.Argv, " ")
	if !strings.Contains(got, "docker compose pull db") || !strings.Contains(got, "docker compose up -d db") {
		t.Fatalf("argv should target only the db compose service: %v", p.Argv)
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

// A compose deploy must validate before it pulls. `up -d app` on a project whose
// image variable is unset fails with "invalid service", naming neither the
// variable nor the file it comes from — which is the state every freshly
// provisioned standard-web box is in.
func TestComposeDeployValidatesBeforePulling(t *testing.T) {
	p, err := Build(&registry.Service{
		Name: "web", Host: "box",
		Deploy: &registry.Deploy{Method: "compose", Path: "/srv/proj", Service: "app"},
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	cmd := strings.Join(p.Argv, " ")

	if !strings.Contains(cmd, "up --dry-run -d app") {
		t.Errorf("deploy must pre-flight with `up --dry-run`, got: %s", cmd)
	}
	// `config --quiet` is not a substitute: a profiled service stays out of the
	// model `config` validates even when named, so it exits 0 on a project
	// `up -d <svc>` refuses.
	if strings.Contains(cmd, "config --quiet") {
		t.Errorf("config --quiet does not catch an empty image; got: %s", cmd)
	}
	if !strings.Contains(cmd, "/srv/proj/.env") {
		t.Errorf("the hint must name the env file to edit, got: %s", cmd)
	}
	if i, j := strings.Index(cmd, "--dry-run"), strings.Index(cmd, "compose pull"); i < 0 || j < 0 || i > j {
		t.Errorf("the check must come before the pull, got: %s", cmd)
	}
}

func TestComposeDeployWholeStackStillValidates(t *testing.T) {
	p, err := Build(&registry.Service{
		Name: "web", Host: "box",
		Deploy: &registry.Deploy{Method: "compose", Path: "/srv/proj"},
	})
	if err != nil {
		t.Fatalf("Build: %v", err)
	}
	cmd := strings.Join(p.Argv, " ")
	if !strings.Contains(cmd, "up --dry-run -d ") && !strings.Contains(cmd, "up --dry-run -d>") {
		t.Errorf("whole-stack deploy must pre-flight too, got: %s", cmd)
	}
	if !strings.Contains(cmd, "this stack") {
		t.Errorf("message should say 'this stack' when no service is named, got: %s", cmd)
	}
}
