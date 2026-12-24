package deploy

import (
	"fmt"
	"strconv"
	"strings"

	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/shellquote"
)

// repositoryOfRef cuts the tag and digest off each image ref on its stdin,
// leaving a registry port.
const repositoryOfRef = `sed -e 's/@.*//' -e 's/:[^:/]*$//'`

// BuildImageCleanup returns the plan that removes a compose service's old
// images from its box after a healthy deploy. It looks at the repository of
// each container the deploy started (deploy.service's, or the whole
// project's), the ref's tag and digest cut off, and lists that repository's
// images, untagged ones that still carry its digest included. Each image a
// container on the box uses, running or stopped, stays, and so do the newest
// keep others. The rest are removed by id with a plain `docker rmi`, so
// Docker refuses one that is in use. It never prunes and never touches
// volumes.
//
// The plan prints one line per repository, "<repository> <removed>", and
// exits non-zero when a read or a removal failed.
func BuildImageCleanup(svc *registry.Service, keep int) (*Plan, error) {
	d := svc.Deploy
	if d == nil || d.Method != "compose" {
		return nil, fmt.Errorf("service %q: only a compose deploy has images to clean up", svc.Name)
	}
	target := ""
	if d.Service != "" {
		target = " " + shellquote.Quote(d.Service)
	}
	cmd := fmt.Sprintf(`cd %s || exit 1; `+
		`cids=$(docker compose ps -a -q%s) || exit 1; [ -n "$cids" ] || exit 0; `+
		`repos=$(docker inspect -f '{{.Config.Image}}' $cids | `+repositoryOfRef+` | sort -u) || exit 1; `+
		`all=$(docker ps -a -q) || exit 1; `+
		`used=$(for c in $all; do docker inspect -f '{{.Image}}' "$c"; done) || exit 1; `+
		`rc=0; for repo in $repos; do `+
		`ids=$(docker images --no-trunc -q "$repo" | sort -u) || { rc=1; continue; }; `+
		`[ -n "$ids" ] || continue; `+
		`old=$(docker image inspect -f '{{.Created}} {{.Id}}' $ids | sort -r | `+
		`while read -r _ id; do printf '%%s\n' "$used" | grep -qxF "$id" || echo "$id"; done | tail -n +%d); `+
		`n=0; for id in $old; do docker rmi "$id" >/dev/null && n=$((n+1)) || rc=1; done; `+
		`echo "$repo $n"; done; exit "$rc"`,
		shellquote.Quote(d.Path), target, keep+1)
	return &Plan{
		Argv:   []string{"sh", "-c", cmd},
		Dir:    d.Path,
		Remote: svc,
		Note:   fmt.Sprintf("remove old images of %s on %s, keeping those in use and the newest %d", svc.Name, svc.Host, keep),
	}, nil
}

// ImagesRemoved reads what the plan of BuildImageCleanup printed: each
// repository it removed images of, with how many.
func ImagesRemoved(out string) map[string]int {
	removed := map[string]int{}
	for _, line := range strings.Split(strings.TrimSpace(out), "\n") {
		repo, n, ok := strings.Cut(strings.TrimSpace(line), " ")
		if c, err := strconv.Atoi(n); ok && err == nil && c > 0 {
			removed[repo] = c
		}
	}
	return removed
}
