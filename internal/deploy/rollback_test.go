package deploy

import (
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/madelinecameron/houseparty/internal/registry"
)

const (
	oldCommit = "0123456789abcdef0123456789abcdef01234567"
	oldImage  = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
)

func composeRollbackService() *registry.Service {
	return &registry.Service{
		Name: "web", Host: "box", Connect: registry.ConnectSSH,
		Deploy: &registry.Deploy{Method: "compose", Path: "/srv/p", Service: "app", Rollback: true},
	}
}

func TestPreviousCommand(t *testing.T) {
	files, err := PreviousCommand(filesService("/home/bot/scripts", "bot", ""))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(files, " "); !strings.HasPrefix(got, "sudo -n -u bot sh -c") || !strings.Contains(got, "/home/bot/scripts/REVISION") {
		t.Errorf("files = %q", got)
	}
	compose, err := PreviousCommand(composeRollbackService())
	if err != nil {
		t.Fatal(err)
	}
	if got := compose[2]; !strings.Contains(got, "docker compose ps -a -q 'app'") || !strings.Contains(got, "{{.Image}}") {
		t.Errorf("compose = %q", got)
	}
}

func TestParsePrevious(t *testing.T) {
	files, compose := filesService("/x", "", ""), composeRollbackService()
	for _, c := range []struct {
		svc     *registry.Service
		in      string
		want    string
		wantErr bool
	}{
		{files, oldCommit + "\n", oldCommit, false},
		{files, "", "", false},
		{files, "main; reboot", "", true},
		{compose, oldImage + "\n", oldImage, false},
		{compose, oldCommit, "", true},
	} {
		got, err := ParsePrevious(c.svc, c.in)
		if got != c.want || (err != nil) != c.wantErr {
			t.Errorf("ParsePrevious(%s, %q) = %q, %v", c.svc.Deploy.Method, c.in, got, err)
		}
	}
}

func TestComposeRollbackTagsThePreviousImage(t *testing.T) {
	p, err := BuildRollback(composeRollbackService(), oldImage)
	if err != nil {
		t.Fatal(err)
	}
	cmd := p.Argv[2]
	if strings.Contains(cmd, "config --images") {
		t.Errorf("config --images lists dependencies and skips profiled services; read the ref from the container:\n%s", cmd)
	}
	for _, want := range []string{"docker compose ps -a -q 'app'", "{{.Config.Image}}", "docker tag '" + oldImage + "' \"$ref\"", "docker compose up -d --pull never 'app'"} {
		if !strings.Contains(cmd, want) {
			t.Errorf("command lacks %q:\n%s", want, cmd)
		}
	}
	if !strings.Contains(cmd, `docker tag "$cur" "$ref"`) {
		t.Errorf("command must point the ref back at the image it named before:\n%s", cmd)
	}
	if p.Dir != "/srv/p" || p.Remote == nil || p.HasStdin() {
		t.Errorf("plan = %+v", p)
	}
}

func TestFilesRollbackShipsThePreviousCommit(t *testing.T) {
	root := t.TempDir()
	repo := filepath.Join(root, "repo")
	git(t, root, "init", "-q", "-b", "trunk", repo)
	write(t, filepath.Join(repo, "job.py"), "v1\n")
	git(t, repo, "add", ".")
	git(t, repo, "commit", "-q", "-m", "one")
	first := git(t, repo, "rev-parse", "HEAD")
	write(t, filepath.Join(repo, "job.py"), "v2\n")
	git(t, repo, "commit", "-q", "-am", "two")
	clone := filepath.Join(root, "clone")
	git(t, root, "clone", "-q", "-b", "trunk", repo, clone)

	svc := filesService(filepath.Join(root, "dest"), "", "")
	svc.Deploy.Checkout = clone
	svc.Deploy.Paths = nil
	p, err := BuildRollback(svc, first)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.Note, first[:12]) {
		t.Errorf("note = %q", p.Note)
	}
	if err := p.Archive.Fetch(runGitForTest); err != nil {
		t.Fatal(err)
	}
	if p.Archive.Rev != first {
		t.Errorf("Rev = %s, want the pinned %s", p.Archive.Rev, first)
	}
	if _, err := BuildRollback(svc, ""); err == nil {
		t.Error("an empty previous revision must not plan a rollback")
	}
}

// A box shaped like widgets: app sits behind a profile and depends on db, so
// `compose config --images app` would print postgres first. The rollback must
// tag the app's own image ref, read from its container.
func TestComposeRollbackTagsTheServicesOwnRef(t *testing.T) {
	bin, dir := t.TempDir(), t.TempDir()
	fake := `#!/bin/sh
log="` + bin + `/calls"
echo "$*" >>"$log"
case "$*" in
  "compose ps -a -q app") echo appcid ;;
  "compose ps -a -q") printf 'appcid\ndbcid\n' ;;
  "compose config --images"*) printf 'postgres:16\nghcr.io/acme/app:new\n' ;;
  "inspect -f {{.Config.Image}} appcid") echo ghcr.io/acme/app:new ;;
  "image inspect -f {{.Id}} ghcr.io/acme/app:new") echo ` + newImage + ` ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	p, err := BuildRollback(composeRollbackService(), oldImage)
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(p.Argv[0], p.Argv[1:]...)
	c.Dir = dir
	c.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("rollback: %v\n%s", err, out)
	}
	calls, _ := os.ReadFile(filepath.Join(bin, "calls"))
	if !strings.Contains(string(calls), "tag "+oldImage+" ghcr.io/acme/app:new\n") {
		t.Errorf("want the old image tagged as the app's ref, calls:\n%s", calls)
	}
	if strings.Contains(string(calls), "postgres:16") && strings.Contains(string(calls), "tag "+oldImage+" postgres") {
		t.Errorf("tagged a dependency's image:\n%s", calls)
	}
	if strings.Contains(string(out), "warning") {
		t.Errorf("no warning expected:\n%s", out)
	}
	assertOrder(t, string(calls), "tag "+oldImage+" ghcr.io/acme/app:new\n", "compose up -d --pull never app\n", "tag "+newImage+" ghcr.io/acme/app:new\n")
}

// The canary case: whoami's rollback must leave traefik/whoami:v1.10.3
// naming the v1.10.3 image, not the one it rolled back to, even when the
// rollback's `up` fails.
func TestComposeRollbackPutsTheTagBack(t *testing.T) {
	for _, upFails := range []bool{false, true} {
		bin, dir := t.TempDir(), t.TempDir()
		up := "exit 0"
		if upFails {
			up = "exit 1"
		}
		fake := `#!/bin/sh
echo "$*" >>"` + bin + `/calls"
case "$*" in
  "compose ps -a -q app") echo appcid ;;
  "inspect -f {{.Config.Image}} appcid") echo traefik/whoami:v1.10.3 ;;
  "image inspect -f {{.Id}} traefik/whoami:v1.10.3") echo ` + newImage + ` ;;
  "compose up"*) ` + up + ` ;;
esac
exit 0
`
		if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(fake), 0o755); err != nil {
			t.Fatal(err)
		}
		p, err := BuildRollback(composeRollbackService(), oldImage)
		if err != nil {
			t.Fatal(err)
		}
		c := exec.Command(p.Argv[0], p.Argv[1:]...)
		c.Dir = dir
		c.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
		out, err := c.CombinedOutput()
		if (err != nil) != upFails {
			t.Errorf("up fails=%v: err = %v\n%s", upFails, err, out)
		}
		if upFails && !strings.Contains(string(out), "rollback failed: could not start app") {
			t.Errorf("want the failure reported:\n%s", out)
		}
		calls, _ := os.ReadFile(filepath.Join(bin, "calls"))
		lines := strings.Split(strings.TrimSpace(string(calls)), "\n")
		if last := lines[len(lines)-1]; last != "tag "+newImage+" traefik/whoami:v1.10.3" {
			t.Errorf("up fails=%v: the last call must put the tag back, got %q; calls:\n%s", upFails, last, calls)
		}
	}
}

// assertOrder checks that each of want appears in calls, in order.
func assertOrder(t *testing.T, calls string, want ...string) {
	t.Helper()
	at := 0
	for _, w := range want {
		i := strings.Index(calls[at:], w)
		if i < 0 {
			t.Errorf("calls lack %q after offset %d:\n%s", w, at, calls)
			return
		}
		at += i + len(w)
	}
}

const (
	oldImage2 = "sha256:fedcba9876543210fedcba9876543210fedcba9876543210fedcba9876543210"
	newImage  = "sha256:200689790a0a0000000000000000000000000000000000000000000000000000"
	newImage2 = "sha256:1111111111111111111111111111111111111111111111111111111111111111"
)

func stackService() *registry.Service {
	return &registry.Service{
		Name: "stack", Host: "box", Connect: registry.ConnectSSH,
		Deploy: &registry.Deploy{Method: "compose", Path: "/srv/p", Rollback: true},
	}
}

func TestParseStackPrevious(t *testing.T) {
	got, err := ParsePrevious(stackService(), "app "+oldImage+"\npreflight "+oldImage2+"\n")
	if err != nil || got != "app="+oldImage+",preflight="+oldImage2 {
		t.Fatalf("got %q, %v", got, err)
	}
	if _, err := ParsePrevious(stackService(), "app "+oldImage+"\nbad; reboot "+oldImage2); err == nil {
		t.Error("a service name that is not one must be rejected")
	}
	if _, err := ParsePrevious(stackService(), "app latest"); err == nil {
		t.Error("an image that is not an id must be rejected")
	}
	cmd, err := PreviousCommand(stackService())
	if err != nil || !strings.Contains(cmd[2], "docker compose ps -a -q |") || !strings.Contains(cmd[2], "config --services") {
		t.Errorf("previous command = %v, %v", cmd, err)
	}
	if got := DescribePrevious("app=" + oldImage + ",preflight=" + oldImage2); got != "2 services' previous images" {
		t.Errorf("DescribePrevious = %q", got)
	}
}

// app and a one-shot preflight: both images go back, under each one's own
// ref, and the whole stack comes up without a pull.
func TestStackRollbackTagsEveryServiceThenUps(t *testing.T) {
	bin, dir := t.TempDir(), t.TempDir()
	fake := `#!/bin/sh
echo "$*" >>"` + bin + `/calls"
case "$*" in
  "compose ps -a -q app") echo appcid ;;
  "compose ps -a -q preflight") echo precid ;;
  "compose ps -a -q gone") ;;
  "inspect -f {{.Config.Image}} appcid") echo acme/app:main ;;
  "inspect -f {{.Config.Image}} precid") echo acme/app-preflight:main ;;
  "image inspect -f {{.Id}} acme/app:main") echo ` + newImage + ` ;;
  "image inspect -f {{.Id}} acme/app-preflight:main") echo ` + newImage2 + ` ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	p, err := BuildRollback(stackService(), "app="+oldImage+",gone="+oldImage2+",preflight="+oldImage2)
	if err != nil {
		t.Fatal(err)
	}
	c := exec.Command(p.Argv[0], p.Argv[1:]...)
	c.Dir = dir
	c.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	out, err := c.CombinedOutput()
	if err != nil {
		t.Fatalf("rollback: %v\n%s", err, out)
	}
	calls, _ := os.ReadFile(filepath.Join(bin, "calls"))
	for _, want := range []string{
		"tag " + oldImage + " acme/app:main\n",
		"tag " + oldImage2 + " acme/app-preflight:main\n",
		"compose up -d --pull never\n",
	} {
		if !strings.Contains(string(calls), want) {
			t.Errorf("calls lack %q:\n%s", want, calls)
		}
	}
	if i, j := strings.Index(string(calls), "tag "+oldImage2), strings.Index(string(calls), "compose up"); i > j {
		t.Errorf("every tag must come before the up:\n%s", calls)
	}
	assertOrder(t, string(calls), "compose up -d --pull never\n", "tag "+newImage+" acme/app:main\n", "tag "+newImage2+" acme/app-preflight:main\n")
	if !strings.Contains(string(out), "gone has no container now; skipped") {
		t.Errorf("a service with no container is skipped, not fatal:\n%s", out)
	}
}

const oldPostgres = "sha256:5555555555555555555555555555555555555555555555555555555555555555"

// The services an `up app` replaced are the ones whose image id changed;
// postgres kept its image and stays out of the target.
func TestReplacedTarget(t *testing.T) {
	svc := composeRollbackService()
	before := map[string]string{"app": oldImage, "connectors": oldImage2, "postgres": oldPostgres}
	both := map[string]string{"app": newImage, "connectors": newImage2, "postgres": oldPostgres}
	if got := ReplacedTarget(svc, oldImage, before, both); got != "app="+oldImage+",connectors="+oldImage2 {
		t.Errorf("app and connectors replaced: %q", got)
	}
	onlyApp := map[string]string{"app": newImage, "connectors": oldImage2, "postgres": oldPostgres}
	if got := ReplacedTarget(svc, oldImage, before, onlyApp); got != oldImage {
		t.Errorf("only app replaced: %q, want the bare id", got)
	}
	if got := ReplacedTarget(svc, "", before, both); got != "" {
		t.Errorf("nothing to roll back to: %q", got)
	}
	got, err := ParsePrevious(svc, "app="+oldImage+",connectors="+oldImage2)
	if err != nil || got != "app="+oldImage+",connectors="+oldImage2 {
		t.Errorf("ParsePrevious of a several-service target = %q, %v", got, err)
	}
	images, err := ParseImages(svc, "app "+oldImage+"\nconnectors "+oldImage2+"\n")
	if err != nil || len(images) != 2 || images["connectors"] != oldImage2 {
		t.Errorf("ParseImages = %v, %v", images, err)
	}
	if cmd := ImagesCommand(svc)[2]; strings.Contains(cmd, "config --services") {
		t.Errorf("the read must keep profiled services:\n%s", cmd)
	}
}

// app and the connectors it depends on go back: both images tagged under
// their own refs, then one `up` of app without a pull, then both tags put
// back.
func TestComposeRollbackOfAppAndItsReplacedDependency(t *testing.T) {
	bin, dir := t.TempDir(), t.TempDir()
	fake := `#!/bin/sh
echo "$*" >>"` + bin + `/calls"
case "$*" in
  "compose ps -a -q app") echo appcid ;;
  "compose ps -a -q connectors") echo concid ;;
  "inspect -f {{.Config.Image}} appcid") echo acme/app:main ;;
  "inspect -f {{.Config.Image}} concid") echo acme/connectors:main ;;
  "image inspect -f {{.Id}} acme/app:main") echo ` + newImage + ` ;;
  "image inspect -f {{.Id}} acme/connectors:main") echo ` + newImage2 + ` ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	p, err := BuildRollback(composeRollbackService(), "app="+oldImage+",connectors="+oldImage2)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(p.Note, "compose service app") || !strings.Contains(p.Note, "2 services' previous images") {
		t.Errorf("note = %q", p.Note)
	}
	c := exec.Command(p.Argv[0], p.Argv[1:]...)
	c.Dir = dir
	c.Env = append(os.Environ(), "PATH="+bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	if out, err := c.CombinedOutput(); err != nil {
		t.Fatalf("rollback: %v\n%s", err, out)
	}
	calls, _ := os.ReadFile(filepath.Join(bin, "calls"))
	if strings.Count(string(calls), "compose up") != 1 {
		t.Errorf("want exactly one up:\n%s", calls)
	}
	assertOrder(t, string(calls),
		"tag "+oldImage+" acme/app:main\n", "tag "+oldImage2+" acme/connectors:main\n",
		"compose up -d --pull never app\n",
		"tag "+newImage+" acme/app:main\n", "tag "+newImage2+" acme/connectors:main\n")
}
