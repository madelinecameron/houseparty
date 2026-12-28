package cli

import (
	"fmt"
	"maps"
	"os/exec"
	"slices"
	"strings"

	"github.com/madelinecameron/houseparty/internal/deploy"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/ui"
)

// imagesKept is how many images of a repository, besides those in use, the
// clean-up after a healthy compose deploy leaves on the box.
const imagesKept = 3

// boxName is the machine a service runs on, for messages.
func boxName(svc *registry.Service) string {
	if svc.Machine != "" {
		return svc.Machine
	}
	return svc.Host
}

// cleansImages says whether a deploy of svc removes its old images once
// healthy: a compose deploy, healthy after a passed watch or, with no watch,
// after the health check that deploy.rollback runs.
func cleansImages(svc *registry.Service, watch bool) bool {
	return svc.Deploy.Method == "compose" && (watch || (svc.Deploy.Rollback && hasHealth(svc)))
}

// printImageCleanupPlan is what --dry-run shows for the clean-up.
func (ctx *Context) printImageCleanupPlan(svc *registry.Service) {
	fmt.Fprintf(ctx.Out, "%s then, once healthy, removes old images of the repositories in %s's compose project on %s, keeping those in use and the newest %d\n",
		ui.Dim("#"), svc.Name, boxName(svc), imagesKept)
}

// cleanImages removes the old images of a compose service after a healthy
// deploy (deploy.BuildImageCleanup). A failure is only a warning: the deploy
// already happened.
func (ctx *Context) cleanImages(svc *registry.Service) {
	plan, err := deploy.BuildImageCleanup(svc, imagesKept)
	if err == nil {
		var argv []string
		if argv, err = ctx.boxCommand(svc, plan.Argv); err == nil {
			c := exec.Command(argv[0], argv[1:]...)
			var stderr strings.Builder
			c.Stderr = &stderr
			out, runErr := c.Output()
			removed := deploy.ImagesRemoved(string(out))
			for _, repo := range slices.Sorted(maps.Keys(removed)) {
				fmt.Fprintln(ctx.Err, ui.OK(fmt.Sprintf("removed %d old images of %s on %s", removed[repo], repo, boxName(svc))))
			}
			if err = runErr; err != nil {
				if msg := strings.TrimSpace(stderr.String()); msg != "" {
					err = fmt.Errorf("%w: %s", err, msg)
				}
			}
		}
	}
	if err != nil {
		fmt.Fprintf(ctx.Err, "warning: could not remove old images on %s: %v\n", boxName(svc), err)
	}
}
