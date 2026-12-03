package connect

import (
	"os/exec"
	"reflect"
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
	svc := &registry.Service{Name: "web", Role: registry.RoleApp, Connect: registry.ConnectSSH, Host: "box", SSHPort: 2222, User: "deploy"}
	p, _ := Build(svc, Options{})
	if got := argvString(p); got != "ssh -p 2222 deploy@box" {
		t.Fatalf("argv = %q", got)
	}
}

// Port is where the service listens. Using it for ssh sent every deploy of an
// app on :8787 to `ssh -p 8787`.
func TestServicePortIsNotTheSSHPort(t *testing.T) {
	svc := &registry.Service{Name: "api", Role: registry.RoleApp, Connect: registry.ConnectSSH, Host: "box", Port: 8787, User: "operator"}
	p, _ := Build(svc, Options{})
	if got := argvString(p); got != "ssh operator@box" {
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
	if got := argvString(p); got != "tailscale ssh box 'uptime'" {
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

// The invariant the whole fix rests on: ssh joins everything after the target
// with spaces and hands the remote login shell one string to re-split. So a
// remote command has to leave here as exactly one argv element, whatever it
// contains — otherwise the boundaries are gone and `sh -c cd /srv && ...`
// arrives as `sh -c cd` with the rest running in the login directory.
func TestRemoteCommandIsOneArgvElement(t *testing.T) {
	cases := []struct {
		name    string
		svc     *registry.Service
		command []string
		fixed   int // argv elements before the remote word
	}{
		{
			"deploy: compose over tailscale ssh",
			&registry.Service{Name: "web", Connect: registry.ConnectTailscaleSSH, Host: "box"},
			[]string{"sh", "-c", "cd /srv/app && docker compose pull && docker compose up -d"},
			3, // tailscale ssh box
		},
		{
			"run: an operator command with arguments",
			&registry.Service{Name: "web", Connect: registry.ConnectSSH, Host: "box"},
			[]string{"journalctl", "-u", "app", "--since", "1 hour ago"},
			2, // ssh box
		},
		{
			"provenance: revision_from=file",
			&registry.Service{Name: "web", Connect: registry.ConnectSSH, Host: "box"},
			[]string{"cat", "/srv/app/REVISION"},
			2,
		},
		{
			"provenance: revision_from=image-label",
			&registry.Service{Name: "web", Connect: registry.ConnectSSH, Host: "box"},
			[]string{"sh", "-c", `docker inspect --format '{{ index .Config.Labels "x" }}' 'web'`},
			2,
		},
		{
			"render ssh loses boundaries the same way",
			&registry.Service{Name: "web", Connect: registry.ConnectRenderSSH, ProviderID: "srv-1"},
			[]string{"cat", "/srv/app/REVISION"},
			3, // render ssh srv-1
		},
		{
			"a path with a space, which the old code could not express at all",
			&registry.Service{Name: "web", Connect: registry.ConnectSSH, Host: "box"},
			[]string{"sh", "-c", "cd '/srv/my app' && pwd"},
			2,
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p, err := Build(c.svc, Options{Command: c.command})
			if err != nil {
				t.Fatalf("Build: %v", err)
			}
			if got := len(p.Argv) - c.fixed; got != 1 {
				t.Fatalf("%d elements after the target, want 1: %#v", got, p.Argv)
			}
			// And it must survive a shell: the box has to see the original argv.
			script := "printf '%s\\0' " + p.Argv[len(p.Argv)-1]
			out, err := exec.Command("/bin/sh", "-c", script).Output()
			if err != nil {
				t.Fatalf("sh -c %q: %v", script, err)
			}
			got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
			if !reflect.DeepEqual(got, c.command) {
				t.Errorf("the box would see %#v, want %#v", got, c.command)
			}
		})
	}
}

// --dry-run prints the plan. The remote word is already quoted, so quoting it a
// second time would show the operator something they could not paste.
func TestStringDoesNotDoubleQuoteTheRemoteWord(t *testing.T) {
	svc := &registry.Service{Name: "web", Connect: registry.ConnectSSH, Host: "box"}
	p, _ := Build(svc, Options{Command: []string{"sh", "-c", "cd /srv/app && pwd"}})
	want := `ssh box 'sh' '-c' 'cd /srv/app && pwd'`
	if got := p.String(); got != want {
		t.Errorf("String() = %s\nwant        %s", got, want)
	}
}

func TestSSHThroughAJump(t *testing.T) {
	svc := &registry.Service{Name: "vm", Role: registry.RoleApp, Connect: registry.ConnectSSH, Host: "192.0.2.98", User: "operator", SSHJump: "operator@jump.example.net"}
	p, _ := Build(svc, Options{})
	if got := argvString(p); got != "ssh -J operator@jump.example.net operator@192.0.2.98" {
		t.Fatalf("argv = %q", got)
	}
}
