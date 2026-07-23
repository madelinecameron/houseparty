// Package deploy plans how a service ships new code. Like connect, it builds a
// command (argv + working dir + env) without executing, so deploys can be shown
// with --dry-run and unit-tested.
package deploy

import (
	"fmt"

	"houseparty/internal/registry"
)

// Plan is a deploy command to run.
type Plan struct {
	Argv   []string
	Dir    string            // working directory, "" = current
	Env    map[string]string // extra env vars
	Remote *registry.Service // set when the deploy runs over ssh on a box
	Note   string
}

// Build returns the deploy plan for a service, or an error if it declares none.
func Build(svc *registry.Service) (*Plan, error) {
	d := svc.Deploy
	if d == nil {
		return nil, fmt.Errorf("service %q has no deploy config", svc.Name)
	}
	switch d.Method {
	case "kamal":
		// Kamal reads config/deploy.yml in the app dir and ships over SSH itself.
		return &Plan{
			Argv: []string{"kamal", "deploy"},
			Dir:  d.Path,
			Env:  d.Env,
			Note: fmt.Sprintf("kamal deploy %s from %s", svc.Name, orDot(d.Path)),
		}, nil
	case "compose":
		// docker compose pull + up -d, executed on the target box via ssh.
		return &Plan{
			Argv:   []string{"sh", "-c", "docker compose pull && docker compose up -d"},
			Dir:    d.Path,
			Remote: svc,
			Note:   fmt.Sprintf("docker compose up -d for %s on %s", svc.Name, svc.Host),
		}, nil
	case "render":
		id := d.Service
		if id == "" {
			id = svc.ProviderID
		}
		if id == "" {
			return nil, fmt.Errorf("service %q: render deploy needs deploy.service or provider_id", svc.Name)
		}
		return &Plan{
			Argv: []string{"render", "deploys", "create", id, "--wait", "--confirm"},
			Note: fmt.Sprintf("trigger Render deploy for %s (%s)", svc.Name, id),
		}, nil
	case "script":
		if d.Command == "" {
			return nil, fmt.Errorf("service %q: deploy method 'script' needs a command", svc.Name)
		}
		return &Plan{
			Argv: []string{"sh", "-c", d.Command},
			Dir:  d.Path,
			Env:  d.Env,
			Note: fmt.Sprintf("run deploy script for %s", svc.Name),
		}, nil
	default:
		return nil, fmt.Errorf("service %q: unknown deploy method %q (kamal|compose|render|script)", svc.Name, d.Method)
	}
}

func orDot(p string) string {
	if p == "" {
		return "."
	}
	return p
}
