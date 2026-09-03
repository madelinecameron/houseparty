// Package deploy plans how a service ships new code. Like connect, it builds a
// command (argv + working dir + env) without executing, so deploys can be shown
// with --dry-run and unit-tested.
package deploy

import (
	"fmt"
	"strings"

	"github.com/madelinecameron/houseparty/internal/registry"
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
	case "compose":
		// docker compose pull + up -d, executed on the target box via ssh. When
		// deploy.service names a compose service, only that container is pulled and
		// recreated — several registry services usually share one compose file.
		target, note := "", fmt.Sprintf("whole stack for %s", svc.Name)
		if d.Service != "" {
			target = " " + d.Service
			note = fmt.Sprintf("compose service %s", d.Service)
		}
		return &Plan{
			Argv:   []string{"sh", "-c", composeCommand(target, d.Path)},
			Dir:    d.Path,
			Remote: svc,
			Note:   fmt.Sprintf("docker compose up -d (%s) on %s", note, svc.Host),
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
		return nil, fmt.Errorf("service %q: unknown deploy method %q (compose|render|script)", svc.Name, d.Method)
	}
}

// composeCommand builds the remote shell for a compose deploy: validate, pull,
// recreate.
//
// The validation step is not ceremony. A compose service whose image resolves to
// an empty string is a *project-level* parse error, so `docker compose up -d
// <svc>` fails with "invalid service \"app\". Must specify either image or
// build" — which says nothing about the variable that is actually unset. In the
// standard-web stack that is exactly the state a freshly provisioned box is in:
// the bootstrap writes an empty APP_IMAGE and tells the operator to set it, and
// anyone who runs the deploy first (the obvious way to check the box works) gets
// the opaque error instead of the instruction.
//
// The pre-flight is `up --dry-run`, not `config`. `config` validates only the
// services in the active model, and a profiled service stays outside that model
// even when it is named on the command line — so the profile is what hides the
// empty image from `config`, and `up` is what activates the profile, pulls the
// service into the model, and only then rejects it.
//
// Measured on Docker Compose v5.3.1, with `profiles: ["app"]` and an empty
// APP_IMAGE: `config --quiet` and `config --quiet app` both exit 0, while
// `up -d app` and `up --dry-run -d app` both fail with `invalid service "app".
// Must specify either image or build`. Remove the profile and `config --quiet`
// starts failing too, which is what shows the profile is doing the hiding.
//
// So `up --dry-run -d <svc>` takes the same path the real command will and fails
// the same way, before anything is pulled or recreated.
//
// Deliberately generic: it never assumes the stack, only that a compose project
// which will not load cannot be deployed.
func composeCommand(target, dir string) string {
	envPath := ".env"
	if dir != "" {
		envPath = dir + "/.env"
	}
	subject := "this stack"
	if target != "" {
		subject = strings.TrimSpace(target)
	}
	return fmt.Sprintf(
		"docker compose up --dry-run -d%s >/dev/null || { "+
			"echo \"deploy aborted: compose cannot start %s (error above)\" >&2; "+
			"echo \"a variable it needs is read from %s — check that it is set\" >&2; "+
			"exit 1; }; "+
			"docker compose pull%s && docker compose up -d%s",
		target, subject, envPath, target, target)
}

// BUG: the pre-flight above cannot reach the condition it tests for until
// the SSH command handling is fixed, and it aborts every compose deploy over ssh in the meantime.
// internal/cli/deploy.go:remoteShell prepends `cd <dir> &&`, then
// internal/connect/connect.go:sshPlan appends the resulting ["sh","-c",...]
// slice to the ssh argv element by element. ssh rejoins its arguments with
// spaces for the remote login shell, so the box receives `sh -c cd <dir> && ...`
// and parses `sh -c cd` as a complete command: the cd is discarded and compose
// runs in the login directory. Verified against a real box — the dry run fails
// with "no configuration file provided: not found", and the abort then blames an
// unset variable in an .env file it never read.
//
// This does convert a silent wrong-directory deploy into a loud failure,
// which is worth something. It is not this check working. Do not read a deploy
// that gets past it as evidence that it does, and fix the SSH command handling before relying on it.
