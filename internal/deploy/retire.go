package deploy

import (
	"strings"

	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/shellquote"
)

// RetireCommand is the remote shell that deletes a service's deploy.retire
// paths, or nil when it has none. It deletes as the ssh user first and goes
// through sudo only for what that could not remove, so a box where the ssh
// user owns the paths needs no sudo rule. A path that is already gone is not
// an error, so the entry can stay in the registry across deploys.
func RetireCommand(svc *registry.Service) []string {
	if svc.Deploy == nil || len(svc.Deploy.Retire) == 0 {
		return nil
	}
	quoted := make([]string, len(svc.Deploy.Retire))
	for i, p := range svc.Deploy.Retire {
		quoted[i] = shellquote.Quote(p)
	}
	paths := strings.Join(quoted, " ")
	return []string{"sh", "-c", "rm -rf -- " + paths + " 2>/dev/null || sudo -n rm -rf -- " + paths}
}
