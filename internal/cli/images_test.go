package cli

import (
	"bytes"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/leadtime"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/secrets"
)

// cleanupImg is the id of image n in the clean-up fixture; a higher n is newer.
func cleanupImg(n int) string { return fmt.Sprintf("sha256:%064d", n) }

// cleanupFixture is a box running one compose service, app, whose container
// uses image 3 of ghcr.io/acme/app. That repository has images 1 to 6
// (6 the newest), and ghcr.io/acme/db, used by no container,
// has images 7 and 8. Its fake docker logs every call to calls and removes
// an image from the lists on rmi; with fail-rmi present, rmi fails.
type cleanupFixture struct {
	ctx   *Context
	out   *bytes.Buffer
	state string
}

func newCleanupFixture(t *testing.T, health string) *cleanupFixture {
	t.Helper()
	isolatedHome(t)
	localSSH(t)
	f := &cleanupFixture{state: t.TempDir()}
	for n := 1; n <= 8; n++ {
		repo := "app"
		if n > 6 {
			repo = "db"
		}
		f.write(t, "repo/"+repo, cleanupImg(n), true)
		f.write(t, "created/"+cleanupImg(n), fmt.Sprintf("2026-12-%02dT10:00:00Z", n), false)
	}
	bin := t.TempDir()
	fake := `#!/bin/sh
S=` + f.state + `
echo "$*" >>"$S/calls"
case "$1 $2" in
"compose ps") echo cid-app ;;
"compose "*) ;;
"ps -a") echo cid-app ;;
"inspect -f")
  case "$3" in
  "{{.Config.Image}}") echo ghcr.io/acme/app:main ;;
  "{{.Image}}") echo ` + cleanupImg(3) + ` ;;
  *) echo "app ` + cleanupImg(3) + `" ;;
  esac ;;
"images --no-trunc") cat "$S/repo/${4#ghcr.io/acme/}" ;;
"image inspect") shift 4; for id; do echo "$(cat "$S/created/$id") $id"; done ;;
"rmi "*)
  [ ! -f "$S/fail-rmi" ] || { echo "Error response from daemon: conflict: unable to delete $2" >&2; exit 1; }
  grep -vxF "$2" "$S/repo/app" >"$S/tmp"; mv "$S/tmp" "$S/repo/app" ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	manifest := `project: proj
env: prod
services:
  - name: web
    role: app
    connect: ssh
    host: 100.64.0.9
    machine: example-host
    user: me
    health:
      cmd: "` + health + `"
    deploy:
      method: compose
      path: ` + t.TempDir() + `
      service: app
      rollback: true
`
	reg := t.TempDir()
	if err := os.WriteFile(filepath.Join(reg, "prod.yaml"), []byte(manifest), 0o600); err != nil {
		t.Fatal(err)
	}
	f.out = &bytes.Buffer{}
	f.ctx = &Context{
		Cfg: &config.Config{RegistryPath: reg}, Out: f.out, Err: f.out, Resolver: secrets.Default(),
		HealthWithin: 100 * time.Millisecond, HealthEvery: 10 * time.Millisecond,
		PushMetrics: func(history.Record, *leadtime.Report) error { return nil },
	}
	return f
}

func (f *cleanupFixture) write(t *testing.T, name, v string, appendTo bool) {
	t.Helper()
	path := filepath.Join(f.state, name)
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	flag := os.O_CREATE | os.O_WRONLY | os.O_TRUNC
	if appendTo {
		flag = os.O_CREATE | os.O_WRONLY | os.O_APPEND
	}
	fh, err := os.OpenFile(path, flag, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	defer fh.Close()
	if _, err := fh.WriteString(v + "\n"); err != nil {
		t.Fatal(err)
	}
}

func (f *cleanupFixture) read(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join(f.state, name))
	if err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	return string(b)
}

// rmiCalls is every rmi the fake docker saw, in order.
func (f *cleanupFixture) rmiCalls(t *testing.T) []string {
	t.Helper()
	var rmi []string
	for _, line := range strings.Split(f.read(t, "calls"), "\n") {
		if strings.HasPrefix(line, "rmi ") {
			rmi = append(rmi, line)
		}
	}
	return rmi
}

func (f *cleanupFixture) service(t *testing.T) *registry.Service {
	t.Helper()
	m, err := f.ctx.resolve([]string{"proj", "prod", "web"}, "optional")
	if err != nil {
		t.Fatal(err)
	}
	return m.Service
}

func TestHealthyComposeDeployRemovesOldImages(t *testing.T) {
	f := newCleanupFixture(t, "true")
	if err := runDeploy(f.ctx, []string{"proj", "prod", "web"}); err != nil {
		t.Fatalf("%v\n%s", err, f.out)
	}
	want := []string{"rmi " + cleanupImg(2), "rmi " + cleanupImg(1)}
	if got := f.rmiCalls(t); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("rmi calls = %q, want %q\n%s", got, want, f.out)
	}
	left := f.read(t, "repo/app")
	for _, n := range []int{3, 4, 5, 6} {
		if !strings.Contains(left, cleanupImg(n)) {
			t.Errorf("image %d must stay (in use or among the 3 newest), left:\n%s", n, left)
		}
	}
	if !strings.Contains(f.out.String(), "removed 2 old images of ghcr.io/acme/app on example-host") {
		t.Errorf("output lacks the removed line:\n%s", f.out)
	}
	calls := f.read(t, "calls")
	if strings.Contains(calls, "acme/db") {
		t.Errorf("images of another repository must not be looked at:\n%s", calls)
	}
	for _, bad := range []string{"prune", "volume", " -f ", "--force"} {
		for _, line := range strings.Split(calls, "\n") {
			if strings.HasPrefix(line, "rmi") && strings.Contains(line+" ", bad) {
				t.Errorf("rmi call %q has %q", line, bad)
			}
			if bad != " -f " && strings.Contains(line, bad) {
				t.Errorf("docker call %q has %q", line, bad)
			}
		}
	}
}

func TestImageCleanupWithNothingToRemoveIsQuiet(t *testing.T) {
	f := newCleanupFixture(t, "true")
	if err := runDeploy(f.ctx, []string{"proj", "prod", "web"}); err != nil {
		t.Fatalf("%v\n%s", err, f.out)
	}
	f.out.Reset()
	f.ctx.cleanImages(f.service(t))
	if n := len(f.rmiCalls(t)); n != 2 {
		t.Errorf("the second clean-up removed more: %d rmi calls in all", n)
	}
	if s := f.out.String(); s != "" {
		t.Errorf("a clean-up with nothing to remove must print nothing, got:\n%s", s)
	}
}

func TestFailedImageRemovalOnlyWarns(t *testing.T) {
	f := newCleanupFixture(t, "true")
	f.write(t, "fail-rmi", "", false)
	if err := runDeploy(f.ctx, []string{"proj", "prod", "web"}); err != nil {
		t.Fatalf("a failed clean-up must not fail the deploy: %v\n%s", err, f.out)
	}
	if !strings.Contains(f.out.String(), "warning: could not remove old images on example-host: ") ||
		!strings.Contains(f.out.String(), "unable to delete") {
		t.Errorf("want the warning with docker's error:\n%s", f.out)
	}
	recs, _, _ := history.Read(history.Path(config.ConfigDir()))
	if len(recs) != 1 || !recs[0].OK {
		t.Errorf("the deploy must be recorded ok, got %+v", recs)
	}
}

func TestUnhealthyDeployKeepsOldImages(t *testing.T) {
	f := newCleanupFixture(t, "false")
	if err := runDeploy(f.ctx, []string{"proj", "prod", "web"}); err == nil {
		t.Fatalf("want the deploy to fail\n%s", f.out)
	}
	if got := f.rmiCalls(t); len(got) != 0 {
		t.Errorf("a failed deploy must not remove images, got %q", got)
	}
}

func TestWatchRemovesOldImagesOnlyWhenPassed(t *testing.T) {
	for _, result := range []string{history.ResultPassed, history.ResultFailed, history.ResultRolledBack,
		history.ResultRollbackFailed, history.ResultInconclusive} {
		t.Run(result, func(t *testing.T) {
			f := newCleanupFixture(t, "true")
			w := &watched{svc: f.service(t), rec: history.Record{ID: "d1", OK: true}}
			w.end(result, "")
			f.ctx.finishWatch(w, watchOpts{}, 0)
			n := len(f.rmiCalls(t))
			if result == history.ResultPassed && n != 2 {
				t.Errorf("a passed watch must remove the 2 old images, got %d rmi calls\n%s", n, f.out)
			}
			if result != history.ResultPassed && n != 0 {
				t.Errorf("a %s watch must not remove images, got %d rmi calls", result, n)
			}
		})
	}
}

func TestDryRunNamesImageCleanup(t *testing.T) {
	f := newCleanupFixture(t, "true")
	f.ctx.DryRun = true
	if err := runDeploy(f.ctx, []string{"proj", "prod", "web"}); err != nil {
		t.Fatalf("%v\n%s", err, f.out)
	}
	if !strings.Contains(f.out.String(), "removes old images of web's repository on example-host, keeping those in use and the newest 3") {
		t.Errorf("dry run does not name the clean-up:\n%s", f.out)
	}
	if got := f.rmiCalls(t); len(got) != 0 {
		t.Errorf("a dry run must not remove images, got %q", got)
	}
}
