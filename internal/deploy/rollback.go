package deploy

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/shellquote"
)

var (
	commitRe  = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	imageIDRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
)

// PreviousCommand is the remote shell that prints what a service runs now,
// read before a deploy so a rollback can put it back: the commit in
// <path>/REVISION for a files deploy, the image id of the running container
// for a compose deploy. It prints nothing when there is nothing to go back to.
func PreviousCommand(svc *registry.Service) ([]string, error) {
	d := svc.Deploy
	if d == nil {
		return nil, fmt.Errorf("service %q has no deploy config", svc.Name)
	}
	switch d.Method {
	case "files":
		read := "cat " + shellquote.Quote(joinDir(strings.TrimRight(d.Path, "/"), "REVISION")) + " 2>/dev/null || true"
		if d.RunAs != "" {
			return []string{"sudo", "-n", "-u", d.RunAs, "sh", "-c", read}, nil
		}
		return []string{"sh", "-c", read}, nil
	case "compose":
		if d.Service == "" {
			return nil, fmt.Errorf("service %q: rollback needs deploy.service", svc.Name)
		}
		read := fmt.Sprintf(`cd %s && id=$(docker compose ps -a -q %s | head -n 1) && { [ -z "$id" ] || docker inspect -f '{{.Image}}' "$id"; }`,
			shellquote.Quote(d.Path), shellquote.Quote(d.Service))
		return []string{"sh", "-c", read}, nil
	default:
		return nil, fmt.Errorf("service %q: deploy method %q cannot roll back", svc.Name, d.Method)
	}
}

// ParsePrevious checks what PreviousCommand printed. Empty means there is
// nothing to roll back to; anything that is not a commit or image id is an
// error, since it ends up in a command.
func ParsePrevious(svc *registry.Service, out string) (string, error) {
	v := strings.TrimSpace(out)
	if v == "" {
		return "", nil
	}
	re := commitRe
	if svc.Deploy.Method == "compose" {
		re = imageIDRe
	}
	if !re.MatchString(v) {
		return "", fmt.Errorf("service %q: the previous revision %q is not one houseparty can roll back to", svc.Name, v)
	}
	return v, nil
}

// BuildRollback returns the plan that puts previous back. For files it is the
// normal files deploy, shipping the previous commit instead of origin's tip,
// with the same secrets, prune and after. For compose it tags the previous
// image as the service's image and recreates the container without pulling.
// The image ref is read from the service's own container, not from
// `compose config --images <svc>`: that also lists the service's
// dependencies, and leaves out a service behind a profile, so its first line
// can be another service's image (postgres, say). Other services sharing the
// ref keep their containers, but the tag now names the old image on that box,
// so the command warns when it is shared.
func BuildRollback(svc *registry.Service, previous string) (*Plan, error) {
	previous, err := ParsePrevious(svc, previous)
	if err != nil {
		return nil, err
	}
	if previous == "" {
		return nil, fmt.Errorf("service %q: no previous revision to roll back to", svc.Name)
	}
	d := svc.Deploy
	switch d.Method {
	case "files":
		p, err := buildFiles(svc)
		if err != nil {
			return nil, err
		}
		p.Archive.Pin = previous
		p.Note = "roll back: " + strings.Replace(p.Note, "origin/"+p.Archive.Branch, previous[:12], 1)
		return p, nil
	case "compose":
		svcQ := shellquote.Quote(d.Service)
		cmd := fmt.Sprintf(
			`id=$(docker compose ps -a -q %s | head -n 1) && [ -n "$id" ] && `+
				`ref=$(docker inspect -f '{{.Config.Image}}' "$id") && [ -n "$ref" ] && `+
				`docker tag %s "$ref" && docker compose up -d --pull never %s || `+
				`{ echo %s >&2; exit 1; }; `+
				`[ "$(docker compose ps -a -q | xargs docker inspect -f '{{.Config.Image}}' | grep -cxF "$ref")" -le 1 ] || `+
				`echo "warning: other services in this project also use $ref. Their containers keep running, `+
				`but until the next pull, starting them without a pull uses the rolled back image." >&2`,
			svcQ, shellquote.Quote(previous), svcQ,
			shellquote.Quote("rollback failed: could not start "+d.Service+" on image "+previous))
		return &Plan{
			Argv:   []string{"sh", "-c", cmd},
			Dir:    d.Path,
			Remote: svc,
			Note:   fmt.Sprintf("roll back: compose service %s on %s to image %s", d.Service, svc.Host, previous[:19]),
		}, nil
	default:
		return nil, fmt.Errorf("service %q: deploy method %q cannot roll back", svc.Name, d.Method)
	}
}
