// Package connect turns a service into a concrete command to run. Planning is
// separated from execution so the argv can be unit-tested (and shown via
// --dry-run) without ever launching a process.
package connect

import (
	"fmt"
	"net/url"
	"strings"

	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/secrets"
	"github.com/madelinecameron/houseparty/internal/shellquote"
)

// Plan is a fully-resolved command to exec, plus human-facing context.
type Plan struct {
	Argv []string // program + args; Argv[0] is the binary to exec
	// remoteQuoted marks the last element of Argv as an already shell-quoted
	// remote command, so String() does not quote it a second time.
	remoteQuoted bool
	// NeedsSecret is the pointer that must resolve before running (empty if none).
	NeedsSecret string
	// Note explains what the plan does, shown before connecting.
	Note string
	// Sensitive is true when Argv embeds a resolved secret (so callers must not
	// print it). The public String() always redacts.
	Sensitive bool
}

// String renders the plan for display, redacting any embedded connection URL.
func (p Plan) String() string {
	parts := make([]string, len(p.Argv))
	for i, a := range p.Argv {
		if a == secretPlaceholder {
			parts[i] = "<connection-string>" // not yet bound (dry-run)
		} else if p.Sensitive && strings.Contains(a, "://") {
			parts[i] = redactURL(a)
		} else if p.remoteQuoted && i == len(p.Argv)-1 {
			// Already shell-quoted for the remote shell. Quoting it again would
			// show the operator something they could not paste.
			parts[i] = a
		} else if strings.ContainsAny(a, " \t") {
			parts[i] = fmt.Sprintf("%q", a)
		} else {
			parts[i] = a
		}
	}
	return strings.Join(parts, " ")
}

// Options tunes plan construction.
type Options struct {
	DefaultUser string
	Tailnet     string
	// Command, if set, is run non-interactively on the target instead of a shell
	// (e.g. `houseparty run <ref> -- journalctl -u app`).
	Command []string
}

// Build produces the command to reach svc. For shellable services it returns a
// plan immediately; for managed databases it returns a plan whose NeedsSecret
// must be resolved and substituted by BindSecret.
func Build(svc *registry.Service, opt Options) (*Plan, error) {
	switch svc.Connect {
	case registry.ConnectTailscaleSSH:
		return sshPlan("tailscale", svc, opt)
	case registry.ConnectSSH:
		return sshPlan("", svc, opt)
	case registry.ConnectRenderSSH:
		return renderSSHPlan(svc, opt)
	case registry.ConnectProviderAPI:
		return clientPlan(svc, opt)
	default:
		return nil, fmt.Errorf("service %q: cannot join via connect method %q", svc.Name, svc.Connect)
	}
}

func target(svc *registry.Service, opt Options) string {
	host := svc.Host
	user := svc.User
	if user == "" {
		user = opt.DefaultUser
	}
	if user != "" {
		return user + "@" + host
	}
	return host
}

func sshPlan(via string, svc *registry.Service, opt Options) (*Plan, error) {
	if svc.Host == "" {
		return nil, fmt.Errorf("service %q: ssh requires a host", svc.Name)
	}
	var argv []string
	if via == "tailscale" {
		argv = []string{"tailscale", "ssh"}
	} else {
		argv = []string{"ssh"}
	}
	// Both `ssh` and `tailscale ssh` accept -p to select a non-default port.
	if svc.SSHPort != 0 {
		argv = append(argv, "-p", fmt.Sprint(svc.SSHPort))
	}
	if svc.SSHJump != "" && via == "" {
		argv = append(argv, "-J", svc.SSHJump)
	}
	argv = append(argv, target(svc, opt))
	// One element, shell-quoted. ssh joins everything after the target with
	// spaces and hands the remote login shell a single string to re-split, so
	// appending the argv element by element loses every boundary: `sh -c cd /srv
	// && ...` parses as `sh -c cd` and the rest runs in the login directory.
	quoted := len(opt.Command) > 0
	if quoted {
		argv = append(argv, shellquote.Join(opt.Command))
	}
	note := fmt.Sprintf("ssh into %s (%s)", svc.Name, svc.Host)
	if via == "tailscale" {
		note = fmt.Sprintf("tailscale ssh into %s (%s)", svc.Name, svc.Host)
	}
	return &Plan{Argv: argv, Note: note, remoteQuoted: quoted}, nil
}

func renderSSHPlan(svc *registry.Service, opt Options) (*Plan, error) {
	id := svc.ProviderID
	if id == "" && svc.Deploy != nil {
		id = svc.Deploy.Service
	}
	if id == "" {
		return nil, fmt.Errorf("service %q: render-ssh requires provider_id (srv-...)", svc.Name)
	}
	argv := []string{"render", "ssh", id}
	// `render ssh` reaches the box the same way and loses argv boundaries the
	// same way, so it gets the same single quoted word.
	quoted := len(opt.Command) > 0
	if quoted {
		argv = append(argv, shellquote.Join(opt.Command))
	}
	return &Plan{Argv: argv, Note: fmt.Sprintf("render ssh into %s (%s)", svc.Name, id), remoteQuoted: quoted}, nil
}

// clientPlan handles managed data services with no shell: open the right client
// bound to a resolved connection URL.
func clientPlan(svc *registry.Service, opt Options) (*Plan, error) {
	switch svc.Role {
	case registry.RolePostgres:
		return &Plan{
			Argv:        []string{"psql", secretPlaceholder},
			NeedsSecret: svc.ConnectionSecret,
			Note:        fmt.Sprintf("psql into %s", svc.Name),
			Sensitive:   true,
		}, nil
	case registry.RoleRedis:
		return &Plan{
			Argv:        []string{"redis-cli", "-u", secretPlaceholder},
			NeedsSecret: svc.ConnectionSecret,
			Note:        fmt.Sprintf("redis-cli into %s", svc.Name),
			Sensitive:   true,
		}, nil
	default:
		return nil, fmt.Errorf("service %q: connect=provider-api has no shell for role %q; use `houseparty find` for its details", svc.Name, svc.Role)
	}
}

const secretPlaceholder = "\x00SECRET\x00"

// BindSecret substitutes the resolved connection string into a plan built for a
// managed service. Called only after the pointer resolves.
func BindSecret(p *Plan, value string) {
	for i, a := range p.Argv {
		if a == secretPlaceholder {
			p.Argv[i] = value
		}
	}
}

// Resolve is a convenience that builds a plan and, if it needs a secret,
// resolves and binds it using the given resolver.
func Resolve(svc *registry.Service, opt Options, res secrets.Resolver) (*Plan, error) {
	p, err := Build(svc, opt)
	if err != nil {
		return nil, err
	}
	if p.NeedsSecret != "" {
		if res == nil {
			return nil, fmt.Errorf("service %q needs secret %q but no resolver configured", svc.Name, p.NeedsSecret)
		}
		v, err := res.Resolve(p.NeedsSecret)
		if err != nil {
			return nil, err
		}
		BindSecret(p, v)
	}
	return p, nil
}

func redactURL(raw string) string {
	if u, err := url.Parse(raw); err == nil && u.Host != "" {
		if u.User != nil {
			u.User = url.UserPassword(u.User.Username(), "****")
		}
		return u.String()
	}
	return "***"
}
