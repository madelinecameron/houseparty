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

// appKey is what the fake docker prints for the source label, entrypoint
// and command of the images of ghcr.io/acme/app.
const appKey = `https://github.com/acme/app|null|["serve"]`

// cleanupFixture is a box running one compose service, app, whose container
// uses image 3 of ghcr.io/acme/app. That repository has images 1 to 6
// (6 the newest), and ghcr.io/acme/db, used by no container,
// has images 7 and 8. The fake docker reads its state from files: project
// (the compose project's containers), containers/<cid> ("<ref> <image>"),
// repo/<name> (tagged images), tags/<id> (an image's tags), dangling
// (untagged images), created/<id> and key/<id> (label, entrypoint and
// command; none means no label). It logs every call to calls. Like Docker,
// rmi of a tag untags the image and removes it with its last tag, and rmi of
// an id refuses an image with several tags; with fail-rmi present, rmi fails.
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
		f.image(t, n, repo, appKey)
	}
	f.container(t, "cid-app", "ghcr.io/acme/app:main", 3, true)
	bin := t.TempDir()
	fake := `#!/bin/sh
S=` + f.state + `
echo "$*" >>"$S/calls"
case "$1 $2" in
"compose ps") cat "$S/project" ;;
"compose "*) ;;
"ps -a") ls "$S/containers" ;;
"inspect -f")
  f=$3; shift 3
  for c; do
    read -r ref img <"$S/containers/$c"
    case "$f" in
    "{{.Config.Image}} {{.Image}}") echo "$ref $img" ;;
    "{{.Config.Image}}") echo "$ref" ;;
    "{{.Image}}") echo "$img" ;;
    *) echo "app $img" ;;
    esac
  done ;;
"images --filter") cat "$S/dangling" 2>/dev/null ;;
"images --no-trunc") cat "$S/repo/${4#ghcr.io/acme/}" 2>/dev/null ;;
"image inspect")
  f=$4; shift 4
  for id; do
    k=$(cat "$S/key/$id" 2>/dev/null || echo '|null|null')
    case "$f" in
    "{{.Created}}"*) echo "$(cat "$S/created/$id") $id" ;;
    "{{.Id}} {{with index"*) echo "$id $k" ;;
    "{{with index"*) echo "$k" ;;
    "{{range"*) cat "$S/tags/$id" 2>/dev/null ;;
    esac
  done ;;
"rmi "*)
  [ ! -f "$S/fail-rmi" ] || { echo "Error response from daemon: conflict: unable to delete $2" >&2; exit 1; }
  shift
  for r; do
    case $r in
    sha256:*)
      id=$r
      [ "$(cat "$S/tags/$id" 2>/dev/null | wc -l)" -le 1 ] || {
        echo "Error response from daemon: conflict: unable to delete $id (must be forced) - image is referenced in multiple repositories" >&2; exit 1; }
      : >"$S/tags/$id" ;;
    *)
      id=$(grep -lxF "$r" "$S"/tags/*); id=${id##*/}
      grep -vxF "$r" "$S/tags/$id" >"$S/tmp"; mv "$S/tmp" "$S/tags/$id"
      repo=${r%:*}
      grep -q "^$repo:" "$S/tags/$id" && continue
      l="$S/repo/${repo#ghcr.io/acme/}"
      grep -vxF "$id" "$l" >"$S/tmp"; mv "$S/tmp" "$l"
      [ ! -s "$S/tags/$id" ] || continue ;;
    esac
    for l in "$S"/repo/* "$S/dangling"; do
      [ -f "$l" ] || continue
      grep -vxF "$id" "$l" >"$S/tmp"; mv "$S/tmp" "$l"
    done
  done ;;
esac
exit 0
`
	if err := os.WriteFile(filepath.Join(bin, "docker"), []byte(fake), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", bin+string(os.PathListSeparator)+os.Getenv("PATH"))
	manifest := `project: proj
env: prod
machines:
  - {name: core-box, class: internal, provider: physical}
services:
  - name: web
    role: app
    connect: ssh
    host: 100.64.0.9
    machine: core-box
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

// image adds image n to repository repo, or to the untagged images when repo
// is "", with key as its label, entrypoint and command ("" for no label).
// A tagged image n has the tag v<n>. Image n is created at minute n.
func (f *cleanupFixture) image(t *testing.T, n int, repo, key string) {
	t.Helper()
	list := "dangling"
	if repo != "" {
		list = "repo/" + repo
		f.write(t, "tags/"+cleanupImg(n), fmt.Sprintf("ghcr.io/acme/%s:v%d", repo, n), true)
	}
	f.write(t, list, cleanupImg(n), true)
	f.write(t, "created/"+cleanupImg(n), fmt.Sprintf("2026-12-01T10:%02d:00Z", n), false)
	if key != "" {
		f.write(t, "key/"+cleanupImg(n), key, false)
	}
}

// container adds container cid of ref, using image n, to the box and, with
// inProject, to the compose project.
func (f *cleanupFixture) container(t *testing.T, cid, ref string, n int, inProject bool) {
	t.Helper()
	f.write(t, "containers/"+cid, ref+" "+cleanupImg(n), false)
	if inProject {
		f.write(t, "project", cid, true)
	}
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
	want := []string{"rmi ghcr.io/acme/app:v2", "rmi ghcr.io/acme/app:v1"}
	if got := f.rmiCalls(t); strings.Join(got, "\n") != strings.Join(want, "\n") {
		t.Errorf("rmi calls = %q, want %q\n%s", got, want, f.out)
	}
	left := f.read(t, "repo/app")
	for _, n := range []int{3, 4, 5, 6} {
		if !strings.Contains(left, cleanupImg(n)) {
			t.Errorf("image %d must stay (in use or among the 3 newest), left:\n%s", n, left)
		}
	}
	if !strings.Contains(f.out.String(), "removed 2 old images of ghcr.io/acme/app on core-box") {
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
	if !strings.Contains(f.out.String(), "warning: could not remove old images on core-box: ") ||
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
	if !strings.Contains(f.out.String(), "removes old images of the repositories in web's compose project on core-box, keeping those in use and the newest 3") {
		t.Errorf("dry run does not name the clean-up:\n%s", f.out)
	}
	if got := f.rmiCalls(t); len(got) != 0 {
		t.Errorf("a dry run must not remove images, got %q", got)
	}
}

// assertRemoved runs a healthy deploy and checks that rmi ran on exactly the
// images want, oldest last as the clean-up removes them: a tagged image by its
// tags in the repository of its first tag, an untagged one by id.
func (f *cleanupFixture) assertRemoved(t *testing.T, want ...int) {
	t.Helper()
	var w []string
	for _, n := range want {
		arg := cleanupImg(n)
		var own []string
		for _, tag := range strings.Fields(f.read(t, "tags/"+arg)) {
			if len(own) == 0 || strings.HasPrefix(tag, own[0][:strings.LastIndex(own[0], ":")+1]) {
				own = append(own, tag)
			}
		}
		if len(own) > 0 {
			arg = strings.Join(own, " ")
		}
		w = append(w, "rmi "+arg)
	}
	if err := runDeploy(f.ctx, []string{"proj", "prod", "web"}); err != nil {
		t.Fatalf("%v\n%s", err, f.out)
	}
	if got := f.rmiCalls(t); strings.Join(got, "\n") != strings.Join(w, "\n") {
		t.Errorf("rmi calls = %q, want %q\n%s", got, w, f.out)
	}
}

func TestUntaggedOldImagesAreRemoved(t *testing.T) {
	f := newCleanupFixture(t, "true")
	f.write(t, "repo/app", cleanupImg(3), false)
	for n := 12; n <= 17; n++ {
		f.image(t, n, "", appKey)
	}
	f.assertRemoved(t, 14, 13, 12)
	if !strings.Contains(f.out.String(), "removed 3 old images of ghcr.io/acme/app on core-box") {
		t.Errorf("output lacks the removed line:\n%s", f.out)
	}
}

func TestUntaggedImagesOfAnotherBuildStay(t *testing.T) {
	f := newCleanupFixture(t, "true")
	f.write(t, "repo/app", cleanupImg(3), false)
	f.image(t, 9, "", `https://github.com/acme/other|null|["serve"]`)
	f.image(t, 10, "", `https://github.com/acme/app|null|["worker"]`)
	f.image(t, 11, "", "")
	for n := 12; n <= 17; n++ {
		f.image(t, n, "", appKey)
	}
	f.assertRemoved(t, 14, 13, 12)
}

func TestUntaggedImageOfAStoppedContainerStays(t *testing.T) {
	f := newCleanupFixture(t, "true")
	f.write(t, "repo/app", cleanupImg(3), false)
	for n := 12; n <= 17; n++ {
		f.image(t, n, "", appKey)
	}
	f.container(t, "cid-stopped", "ghcr.io/acme/app:old", 12, false)
	f.assertRemoved(t, 14, 13)
}

func TestCleanupCoversTheWholeComposeProject(t *testing.T) {
	f := newCleanupFixture(t, "true")
	const connKey = `https://github.com/acme/conn|null|["run"]`
	f.image(t, 20, "conn", connKey)
	for n := 21; n <= 26; n++ {
		f.image(t, n, "", connKey)
	}
	f.container(t, "cid-conn", "ghcr.io/acme/conn:latest", 26, true)
	f.assertRemoved(t, 2, 1, 22, 21, 20)
	for _, line := range []string{"removed 2 old images of ghcr.io/acme/app on core-box",
		"removed 3 old images of ghcr.io/acme/conn on core-box"} {
		if !strings.Contains(f.out.String(), line) {
			t.Errorf("output lacks %q:\n%s", line, f.out)
		}
	}
}

func TestTaggedAndUntaggedImagesCountTogether(t *testing.T) {
	f := newCleanupFixture(t, "true")
	f.image(t, 9, "", appKey)
	f.image(t, 10, "", appKey)
	f.assertRemoved(t, 5, 4, 2, 1)
	if !strings.Contains(f.out.String(), "removed 4 old images of ghcr.io/acme/app on core-box") {
		t.Errorf("output lacks the removed line:\n%s", f.out)
	}
	left := f.read(t, "repo/app") + f.read(t, "dangling")
	for _, n := range []int{3, 6, 9, 10} {
		if !strings.Contains(left, cleanupImg(n)) {
			t.Errorf("image %d must stay, left:\n%s", n, left)
		}
	}
}

func TestImageTaggedInSeveralRepositoriesIsUntagged(t *testing.T) {
	f := newCleanupFixture(t, "true")
	f.write(t, "tags/"+cleanupImg(2), "ghcr.io/acme/app:sha-2", true)
	f.write(t, "tags/"+cleanupImg(1), "ghcr.io/acme/db:v1", true)
	f.write(t, "repo/db", cleanupImg(1), true)
	f.assertRemoved(t, 2, 1)
	if strings.Contains(f.out.String(), "warning") {
		t.Errorf("the clean-up warned:\n%s", f.out)
	}
	if !strings.Contains(f.out.String(), "removed 2 old images of ghcr.io/acme/app on core-box") {
		t.Errorf("output lacks the removed line:\n%s", f.out)
	}
	if left := f.read(t, "repo/app"); strings.Contains(left, cleanupImg(1)) || strings.Contains(left, cleanupImg(2)) {
		t.Errorf("images 1 and 2 must be gone from ghcr.io/acme/app, left:\n%s", left)
	}
	if got := f.read(t, "tags/"+cleanupImg(1)); got != "ghcr.io/acme/db:v1\n" {
		t.Errorf("image 1 must keep its tag in ghcr.io/acme/db, has %q", got)
	}
}
