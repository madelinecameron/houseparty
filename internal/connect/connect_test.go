package connect

import (
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/registry"
)

func argvString(p *Plan) string { return strings.Join(p.Argv, " ") }

func TestTailscaleSSHPlan(t *testing.T) {
	svc := &registry.Service{Name: "web", Role: registry.RoleApp, Connect: registry.ConnectTailscaleSSH, Host: "acme-prod-web"}
	p, err := Build(svc, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if got := argvString(p); got != "tailscale ssh acme-prod-web" {
		t.Fatalf("argv = %q", got)
	}
}

func TestSSHWithUserAndPort(t *testing.T) {
	svc := &registry.Service{Name: "web", Role: registry.RoleApp, Connect: registry.ConnectSSH, Host: "box", Port: 2222, User: "deploy"}
	p, _ := Build(svc, Options{})
	if got := argvString(p); got != "ssh -p 2222 deploy@box" {
		t.Fatalf("argv = %q", got)
	}
}

func TestDefaultUserApplied(t *testing.T) {
	svc := &registry.Service{Name: "web", Connect: registry.ConnectSSH, Host: "box"}
	p, _ := Build(svc, Options{DefaultUser: "operator"})
	if got := argvString(p); got != "ssh operator@box" {
		t.Fatalf("argv = %q", got)
	}
}

func TestRunCommandAppended(t *testing.T) {
	svc := &registry.Service{Name: "web", Connect: registry.ConnectTailscaleSSH, Host: "box"}
	p, _ := Build(svc, Options{Command: []string{"uptime"}})
	if got := argvString(p); got != "tailscale ssh box uptime" {
		t.Fatalf("argv = %q", got)
	}
}

func TestManagedPostgresNeedsSecretAndRedacts(t *testing.T) {
	svc := &registry.Service{
		Name: "db", Role: registry.RolePostgres, Connect: registry.ConnectProviderAPI,
		ConnectionSecret: "op://vault/db/url",
	}
	p, err := Build(svc, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if p.NeedsSecret != "op://vault/db/url" {
		t.Fatalf("NeedsSecret = %q", p.NeedsSecret)
	}
	// Before binding, String must not leak a placeholder as a real arg.
	if !strings.Contains(p.String(), "<connection-string>") {
		t.Fatalf("unbound plan string = %q", p.String())
	}
	// After binding, the URL password is redacted in String().
	BindSecret(p, "postgres://u:secretpw@h:5432/db")
	if strings.Contains(p.String(), "secretpw") {
		t.Fatalf("password leaked in %q", p.String())
	}
	if p.Argv[1] != "postgres://u:secretpw@h:5432/db" {
		t.Fatalf("bound argv did not receive real secret: %v", p.Argv)
	}
}

func TestRedisPlan(t *testing.T) {
	svc := &registry.Service{Name: "cache", Role: registry.RoleRedis, Connect: registry.ConnectProviderAPI, ConnectionSecret: "env://REDIS_URL"}
	p, err := Build(svc, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if p.Argv[0] != "redis-cli" || p.Argv[1] != "-u" {
		t.Fatalf("argv = %v", p.Argv)
	}
}

func TestRenderSSHPlan(t *testing.T) {
	svc := &registry.Service{Name: "web", Connect: registry.ConnectRenderSSH, ProviderID: "srv-abc"}
	p, err := Build(svc, Options{})
	if err != nil {
		t.Fatal(err)
	}
	if argvString(p) != "render ssh srv-abc" {
		t.Fatalf("argv = %q", argvString(p))
	}
}

func TestProviderAPIAppHasNoShell(t *testing.T) {
	svc := &registry.Service{Name: "x", Role: registry.RoleApp, Connect: registry.ConnectProviderAPI}
	if _, err := Build(svc, Options{}); err == nil {
		t.Fatal("expected error: app over provider-api has no shell")
	}
}
