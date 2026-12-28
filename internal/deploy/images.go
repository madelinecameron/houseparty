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

// imageKey prints what ties an untagged image to the image a container uses:
// the source label that docker/metadata-action writes, the entrypoint and the
// command. One repo can build several images, so the label alone is not
// enough. An image without the label prints a key that starts with "|", or
// nothing. Docker leaves an empty field out of an image and then fails a
// template that names it, so every field is read with index.
const imageKey = `{{with index . "Config"}}` +
	`{{with index . "Labels"}}{{with index . "org.opencontainers.image.source"}}{{.}}{{end}}{{end}}` +
	`|{{json (index . "Entrypoint")}}|{{json (index . "Cmd")}}{{end}}`

// repoTags prints each tag of an image, one per line, and nothing for an image
// without tags.
const repoTags = `{{range index . "RepoTags"}}{{println .}}{{end}}`

// BuildImageCleanup returns the plan that removes a compose service's old
// images from its box after a healthy deploy. It looks at each container of
// the compose project (with deploy.service set, the other services' too): the
// repository of its ref, the tag and digest cut off, and the imageKey of the
// image it uses. A repository's candidates are the images `docker images`
// lists for it and the untagged (dangling) images with the same imageKey as
// one of its containers' images; an untagged image without the source label
// is never one. Each image a container on the box uses, running or stopped,
// stays, and so do the newest keep other candidates. The rest are removed with
// a plain `docker rmi`, so Docker refuses one that is in use: a tagged image by
// its tags in the repository, since Docker refuses to remove an image by id
// while it has several tags, and an untagged one by id. An image also tagged
// in another repository keeps those tags and stays. It never prunes and never
// touches volumes.
//
// The plan prints one line per repository, "<repository> <removed>", and
// exits non-zero when a read or a removal failed.
func BuildImageCleanup(svc *registry.Service, keep int) (*Plan, error) {
	d := svc.Deploy
	if d == nil || d.Method != "compose" {
		return nil, fmt.Errorf("service %q: only a compose deploy has images to clean up", svc.Name)
	}
	cmd := fmt.Sprintf(`cd %s || exit 1; `+
		`cids=$(docker compose ps -a -q) || exit 1; [ -n "$cids" ] || exit 0; `+
		`pairs=$(docker inspect -f '{{.Config.Image}} {{.Image}}' $cids | while read -r ref img; do `+
		`key=$(docker image inspect -f '`+imageKey+`' "$img") || exit 1; `+
		`echo "$(printf '%%s\n' "$ref" | `+repositoryOfRef+`) $key"; done) || exit 1; `+
		`repos=$(printf '%%s\n' "$pairs" | cut -d' ' -f1 | sort -u); `+
		`all=$(docker ps -a -q) || exit 1; `+
		`used=$(for c in $all; do docker inspect -f '{{.Image}}' "$c"; done) || exit 1; `+
		`dangling=$(docker images --filter dangling=true --no-trunc -q | sort -u) || exit 1; `+
		`dkeys=; [ -z "$dangling" ] || dkeys=$(docker image inspect -f '{{.Id}} `+imageKey+`' $dangling) || exit 1; `+
		`rc=0; for repo in $repos; do `+
		`ids=$({ docker images --no-trunc -q "$repo"; `+
		`printf '%%s\n' "$dkeys" | while read -r id key; do case $key in (""|"|"*) continue ;; esac; `+
		`printf '%%s\n' "$pairs" | grep -qxF "$repo $key" && echo "$id"; done; } | sort -u) || { rc=1; continue; }; `+
		`[ -n "$ids" ] || continue; `+
		`old=$(docker image inspect -f '{{.Created}} {{.Id}}' $ids | sort -r | `+
		`while read -r _ id; do printf '%%s\n' "$used" | grep -qxF "$id" || echo "$id"; done | tail -n +%d); `+
		`n=0; for id in $old; do `+
		`refs=$(docker image inspect -f '`+repoTags+`' "$id" | while read -r t; do [ "${t%%:*}" = "$repo" ] && echo "$t"; done); `+
		`docker rmi ${refs:-"$id"} >/dev/null && n=$((n+1)) || rc=1; done; `+
		`echo "$repo $n"; done; exit "$rc"`,
		shellquote.Quote(d.Path), keep+1)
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
