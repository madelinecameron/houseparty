package cli

import (
	"os/exec"
	"reflect"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/connect"
	"github.com/madelinecameron/houseparty/internal/deploy"
	"github.com/madelinecameron/houseparty/internal/provenance"
	"github.com/madelinecameron/houseparty/internal/registry"
)

// asShellSees runs the final ssh argv's remote word through a real shell and
// returns the argv the box would actually receive.
func asShellSees(t *testing.T, argv []string) []string {
	t.Helper()
	out, err := exec.Command("/bin/sh", "-c", "printf '%s\\0' "+argv[len(argv)-1]).Output()
	if err != nil {
		t.Fatalf("sh: %v", err)
	}
	return strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
}

// remoteShell had no test, and it is the function that builds the cd the deploy
// depends on. The cd has to still be there once ssh has re-split the string.
func TestRemoteShellKeepsTheCd(t *testing.T) {
	svc := &registry.Service{
		Name: "web", Connect: registry.ConnectSSH, Host: "box",
		Deploy: &registry.Deploy{Method: "compose", Path: "/srv/app", Service: "app"},
	}
	plan, err := deploy.Build(svc)
	if err != nil {
		t.Fatalf("deploy.Build: %v", err)
	}
	cp, err := connect.Build(svc, connect.Options{Command: remoteShell(plan)})
	if err != nil {
		t.Fatalf("connect.Build: %v", err)
	}
	if got := len(cp.Argv) - 2; got != 1 { // ssh box <one word>
		t.Fatalf("%d elements after the target, want 1: %#v", got, cp.Argv)
	}
	seen := asShellSees(t, cp.Argv)
	if len(seen) != 3 || seen[0] != "sh" || seen[1] != "-c" {
		t.Fatalf("the box would see %#v, want [sh -c <script>]", seen)
	}
	if !strings.HasPrefix(seen[2], "cd /srv/app && ") {
		t.Errorf("the cd did not survive; script = %q", seen[2])
	}
}

// A deploy path containing a space is something the old element-by-element
// append could not express at all.
func TestRemoteShellSurvivesASpaceInThePath(t *testing.T) {
	svc := &registry.Service{
		Name: "web", Connect: registry.ConnectSSH, Host: "box",
		Deploy: &registry.Deploy{Method: "compose", Path: "/srv/my app"},
	}
	plan, _ := deploy.Build(svc)
	cp, _ := connect.Build(svc, connect.Options{Command: remoteShell(plan)})
	seen := asShellSees(t, cp.Argv)
	if len(seen) != 3 {
		t.Fatalf("the box would see %d words, want 3: %#v", len(seen), seen)
	}
	if !strings.Contains(seen[2], "/srv/my app") {
		t.Errorf("the path was mangled: %q", seen[2])
	}
}

// readDeployed and readNote both hand provenance's RemoteCmd to connect.Build.
// Neither had a test, and two of the four revision readers run through here.
func TestProvenanceRemoteCommandsSurviveSSH(t *testing.T) {
	cases := []struct {
		name string
		svc  *registry.Service
	}{
		{"revision_from=file", &registry.Service{
			Name: "web", Connect: registry.ConnectSSH, Host: "box",
			Deploy: &registry.Deploy{Method: "compose", Path: "/srv/app"},
			Source: &registry.Source{RevisionFrom: registry.RevisionFromFile},
		}},
		{"revision_from=image-label", &registry.Service{
			Name: "web", Connect: registry.ConnectSSH, Host: "box",
			Source: &registry.Source{RevisionFrom: registry.RevisionFromImageLabel, Container: "web"},
		}},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			read, err := provenance.PlanRead(c.svc)
			if err != nil {
				t.Fatalf("PlanRead: %v", err)
			}
			cp, err := connect.Build(c.svc, connect.Options{Command: read.RemoteCmd})
			if err != nil {
				t.Fatalf("connect.Build: %v", err)
			}
			if got := len(cp.Argv) - 2; got != 1 {
				t.Fatalf("%d elements after the target, want 1: %#v", got, cp.Argv)
			}
			if seen := asShellSees(t, cp.Argv); !reflect.DeepEqual(seen, read.RemoteCmd) {
				t.Errorf("the box would see %#v, want %#v", seen, read.RemoteCmd)
			}
		})
	}
}

// `houseparty run <ref> -- <cmd>` passes an operator-supplied command. Its
// arguments have to arrive intact rather than being re-split on whitespace.
func TestRunCommandArgumentsArriveIntact(t *testing.T) {
	svc := &registry.Service{Name: "web", Connect: registry.ConnectSSH, Host: "box"}
	cmd := []string{"journalctl", "-u", "app", "--since", "1 hour ago", "--grep", "it's here"}
	cp, err := connect.Build(svc, connect.Options{Command: cmd})
	if err != nil {
		t.Fatalf("connect.Build: %v", err)
	}
	if seen := asShellSees(t, cp.Argv); !reflect.DeepEqual(seen, cmd) {
		t.Errorf("the box would see %#v, want %#v", seen, cmd)
	}
}
