package deploy

import (
	"fmt"
	"regexp"
	"sort"
	"strings"

	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/shellquote"
)

var (
	commitRe  = regexp.MustCompile(`^[0-9a-f]{40}([0-9a-f]{24})?$`)
	imageIDRe = regexp.MustCompile(`^sha256:[0-9a-f]{64}$`)
	// composeServiceRe is what compose accepts as a service name.
	composeServiceRe = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9_.-]*$`)
)

// A whole-stack compose rollback target is every service's image id, written
// as "svc=sha256:...,svc2=sha256:..." in service order.
func stackPairs(previous string) []string {
	return strings.Split(previous, ",")
}

// DescribePrevious shortens a rollback target for messages.
func DescribePrevious(previous string) string {
	if strings.Contains(previous, "=") {
		n := len(stackPairs(previous))
		if n == 1 {
			return "1 service's previous image"
		}
		return fmt.Sprintf("%d services' previous images", n)
	}
	if len(previous) > 19 {
		return previous[:19]
	}
	return previous
}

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
			// Every container of the project, one-shots that have exited
			// included, limited to the services a whole-stack `up` starts
			// (no profiled ones), one line per service: "svc sha256:...".
			read := fmt.Sprintf(`cd %s && active=$(docker compose config --services) && `+
				`docker compose ps -a -q | while read -r cid; do `+
				`docker inspect -f '{{index .Config.Labels "com.docker.compose.service"}} {{.Image}}' "$cid"; done | `+
				`while read -r s i; do printf '%%s\n' "$active" | grep -qxF "$s" && echo "$s $i"; done | `+
				`sort | awk '!seen[$1]++'`,
				shellquote.Quote(d.Path))
			return []string{"sh", "-c", read}, nil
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
	if svc.Deploy.Method == "compose" && (svc.Deploy.Service == "" || strings.Contains(v, "=")) {
		pairs, err := parseImages(svc, v)
		if err != nil {
			return "", err
		}
		return strings.Join(pairs, ","), nil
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

// parseImages reads "svc sha256:..." lines, or a "svc=sha256:...,..." target,
// into "svc=sha256:..." pairs.
func parseImages(svc *registry.Service, v string) ([]string, error) {
	lines, sep := strings.Split(v, "\n"), " "
	if strings.Contains(v, "=") {
		lines, sep = stackPairs(v), "="
	}
	var pairs []string
	for _, line := range lines {
		s, id, ok := strings.Cut(strings.TrimSpace(line), sep)
		if !ok || !composeServiceRe.MatchString(s) || !imageIDRe.MatchString(id) {
			return nil, fmt.Errorf("service %q: %q is not a compose service and image id houseparty can roll back to", svc.Name, line)
		}
		pairs = append(pairs, s+"="+id)
	}
	return pairs, nil
}

// ImagesCommand is the remote shell that prints the image id of every
// service of a compose project, profiled ones included, one line per
// service: "svc sha256:...". It is read before and after a deploy of one
// deploy.service, to find the services that deploy replaced.
func ImagesCommand(svc *registry.Service) []string {
	read := fmt.Sprintf(`cd %s && ids=$(docker compose ps -a -q) && for cid in $ids; do `+
		`docker inspect -f '{{index .Config.Labels "com.docker.compose.service"}} {{.Image}}' "$cid"; done | `+
		`sort | awk '!seen[$1]++'`,
		shellquote.Quote(svc.Deploy.Path))
	return []string{"sh", "-c", read}
}

// ParseImages reads what ImagesCommand printed into service -> image id.
func ParseImages(svc *registry.Service, out string) (map[string]string, error) {
	images := map[string]string{}
	v := strings.TrimSpace(out)
	if v == "" {
		return images, nil
	}
	pairs, err := parseImages(svc, v)
	if err != nil {
		return nil, err
	}
	for _, p := range pairs {
		s, id, _ := strings.Cut(p, "=")
		images[s] = id
	}
	return images, nil
}

// ReplacedTarget is the rollback target of a deploy of one deploy.service:
// previous, the named service's image id, plus the previous image of each
// other service whose image id differs between before and after. `up` of the
// named service recreates the dependencies whose image changed, so those are
// the ones to put back. With no other service replaced it is previous as is.
func ReplacedTarget(svc *registry.Service, previous string, before, after map[string]string) string {
	if previous == "" {
		return ""
	}
	pairs := []string{svc.Deploy.Service + "=" + previous}
	for s, id := range before {
		if now, ok := after[s]; ok && now != id && s != svc.Deploy.Service {
			pairs = append(pairs, s+"="+id)
		}
	}
	if len(pairs) == 1 {
		return previous
	}
	sort.Strings(pairs)
	return strings.Join(pairs, ",")
}

// BuildRollback returns the plan that puts previous back. For files it is the
// normal files deploy, shipping the previous commit instead of origin's tip,
// with the same secrets, prune and after. For compose it tags the previous
// image as the service's image and recreates the container without pulling.
// The tag stays on the previous image until the next deploy pulls, so a
// container started later, by a timer's `docker compose run` say, runs what
// the service was rolled back to. A target of several services
// (ReplacedTarget) goes through buildStackRollback.
// The image ref is read from the service's own container, not from
// `compose config --images <svc>`: that also lists the service's
// dependencies, and leaves out a service behind a profile, so its first line
// can be another service's image (postgres, say).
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
		shipping := p.Archive.Shipping()
		p.Archive.Pin, p.Archive.OnBranch = previous, false
		p.Note = "roll back: " + strings.Replace(p.Note, shipping, previous[:12], 1)
		return p, nil
	case "compose":
		if d.Service == "" {
			return buildStackRollback(svc, previous, "",
				fmt.Sprintf("roll back: whole stack for %s on %s to %s", svc.Name, svc.Host, DescribePrevious(previous)))
		}
		if strings.Contains(previous, "=") {
			return buildStackRollback(svc, previous, d.Service,
				fmt.Sprintf("roll back: compose service %s on %s to %s", d.Service, svc.Host, DescribePrevious(previous)))
		}
		svcQ := shellquote.Quote(d.Service)
		cmd := fmt.Sprintf(
			`id=$(docker compose ps -a -q %s | head -n 1) && [ -n "$id" ] && `+
				`ref=$(docker inspect -f '{{.Config.Image}}' "$id") && [ -n "$ref" ] || `+
				`{ echo %s >&2; exit 1; }; `+
				`docker tag %s "$ref" && docker compose up -d --pull never %s || { echo %s >&2; exit 1; }`,
			svcQ, shellquote.Quote("rollback failed: could not read the image of "+d.Service),
			shellquote.Quote(previous), svcQ,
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

// buildStackRollback puts back every service of a whole-stack compose deploy:
// each previous image id is tagged as that service's current image ref (read
// from its container), then the stack comes up without pulling. One-shot
// services are in the list too, so a gate or migration runs again on its old
// image, and `up` waits for it the way the deploy did. Two services that share
// a ref but ran different images cannot both get theirs back; that warns and
// the last one wins.
//
// With up set, it is the rollback of a deploy of that one deploy.service
// which also replaced some of its dependencies (ReplacedTarget): the same
// tags, then `docker compose up -d --pull never <up>`, which recreates them.
func buildStackRollback(svc *registry.Service, previous, up, note string) (*Plan, error) {
	d := svc.Deploy
	pairs := stackPairs(previous)
	quoted := make([]string, len(pairs))
	for i, p := range pairs {
		s, id, ok := strings.Cut(p, "=")
		if !ok || !composeServiceRe.MatchString(s) || !imageIDRe.MatchString(id) {
			return nil, fmt.Errorf("service %q: %q is not a compose service and image id", svc.Name, p)
		}
		quoted[i] = shellquote.Quote(p)
	}
	upArg, failed := "", "rollback failed: the stack did not come up on its previous images"
	if up != "" {
		upArg, failed = " "+shellquote.Quote(up), "rollback failed: could not start "+up+" on its previous images"
	}
	cmd := "set -- " + strings.Join(quoted, " ") + "; tagged=; " +
		`for p; do s=${p%%=*}; img=${p#*=}; ` +
		`cid=$(docker compose ps -a -q "$s" | head -n 1); ` +
		`if [ -z "$cid" ]; then echo "rollback: $s has no container now; skipped" >&2; continue; fi; ` +
		`ref=$(docker inspect -f '{{.Config.Image}}' "$cid") && [ -n "$ref" ] || ` +
		`{ echo "rollback failed: could not read the image of $s" >&2; exit 1; }; ` +
		`case " $tagged " in *" $ref=$img "*) continue ;; *" $ref="*) ` +
		`echo "warning: $ref is shared by services that ran different images; $s's wins" >&2 ;; esac; ` +
		`docker tag "$img" "$ref" || { echo "rollback failed: could not tag $img as $ref" >&2; exit 1; }; ` +
		`tagged="$tagged $ref=$img"; done; ` +
		`docker compose up -d --pull never` + upArg + ` || { echo ` +
		shellquote.Quote(failed) + ` >&2; exit 1; }`
	return &Plan{
		Argv:   []string{"sh", "-c", cmd},
		Dir:    d.Path,
		Remote: svc,
		Note:   note,
	}, nil
}

// TagCommand prints the id of the image a compose service's ref names, which
// is not always the image its container runs.
func TagCommand(svc *registry.Service) string {
	return fmt.Sprintf(`cd %s && id=$(docker compose ps -a -q %s | head -n 1) && ref=$(docker inspect -f '{{.Config.Image}}' "$id") && `+
		`docker image inspect -f '{{.Id}}' "$ref"`, shellquote.Quote(svc.Deploy.Path), shellquote.Quote(svc.Deploy.Service))
}

// RestoreOnBox is the remote shell that puts revision back from what the box
// holds: a files deploy from the kept archive, which is a shell word, and one
// compose service from its image, whose ref then names tag when tag is set.
// It sends nothing to the box, so app.env stays as it is.
func RestoreOnBox(svc *registry.Service, revision, tag, archive string) (string, error) {
	plan, err := BuildRollback(svc, revision)
	if err != nil {
		return "", err
	}
	d := svc.Deploy
	if d.Method == "files" {
		return fmt.Sprintf("{ wc -c <%s && cat %s; } | sh -c %s", archive, archive,
			shellquote.Quote(filesCommand(d.Path, d.RunAs, d.After, d.Prune, false))), nil
	}
	if d.Service == "" {
		return "", fmt.Errorf("service %q: a whole-stack deploy cannot be restored on the box", svc.Name)
	}
	cmd := "cd " + shellquote.Quote(d.Path) + " || exit 1; " + plan.Argv[len(plan.Argv)-1]
	if tag != "" && tag != revision {
		cmd += "; docker tag " + shellquote.Quote(tag) + ` "$ref"`
	}
	return cmd, nil
}
