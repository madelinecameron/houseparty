package registry

import (
	"fmt"
	"net/url"
	"strings"
)

// ServiceURL returns the base URL (scheme and host) of the one service called
// name, taken from its health.http. It is how houseparty finds the shared
// services it talks to itself, such as mailbox and metrics.
func (r *Registry) ServiceURL(name string) (string, error) {
	var found []string
	var base string
	for _, e := range r.Envs {
		for _, s := range e.Services {
			if s.Name != name || s.Health == nil || s.Health.HTTP == "" {
				continue
			}
			u, err := url.Parse(s.Health.HTTP)
			if err != nil || u.Scheme == "" || u.Host == "" {
				return "", fmt.Errorf("%s/%s/%s: health.http %q is not a URL", e.Project, e.Env, name, s.Health.HTTP)
			}
			base = u.Scheme + "://" + u.Host
			found = append(found, e.Project+"/"+e.Env+"/"+name)
		}
	}
	switch len(found) {
	case 0:
		return "", fmt.Errorf("no service named %s with a health.http in the registry at %s", name, r.Root)
	case 1:
		return base, nil
	default:
		return "", fmt.Errorf("more than one service named %s has a health.http: %s", name, strings.Join(found, ", "))
	}
}
