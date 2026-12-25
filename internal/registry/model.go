// Package registry defines the houseparty data model and the loader that reads
// the declarative YAML registry from disk. The registry — a directory of
// per-environment manifests kept in git — is the single source of truth. Live
// systems (Tailscale, provider APIs) are reconciled against it, never the
// other way around.
package registry

import (
	"fmt"
	"io/fs"
	"strconv"
	"time"
)

// ConnectMethod describes how `houseparty join` reaches a service. It is an
// enum rather than an assumption so that a raw VPS (ssh), a managed Postgres
// (provider-api), and a PaaS app (render-ssh) all unify under one `join` verb.
type ConnectMethod string

const (
	// ConnectTailscaleSSH uses `tailscale ssh` — keyless, ACL-gated, audited.
	ConnectTailscaleSSH ConnectMethod = "tailscale-ssh"
	// ConnectSSH uses plain `ssh` with the operator's own keys/agent.
	ConnectSSH ConnectMethod = "ssh"
	// ConnectRenderSSH shells into a Render service via the render CLI.
	ConnectRenderSSH ConnectMethod = "render-ssh"
	// ConnectProviderAPI marks a managed service with no shell. `join` on these
	// opens the role-appropriate client (psql/redis-cli) via a resolved secret.
	ConnectProviderAPI ConnectMethod = "provider-api"
)

// Role is the function a service performs. It drives client selection in
// `join` (a postgres role opens psql, a redis role opens redis-cli).
type Role string

const (
	RoleApp      Role = "app"
	RoleWorker   Role = "worker"
	RolePostgres Role = "postgres"
	RoleRedis    Role = "redis"
	RoleProxy    Role = "proxy"
	RoleCron     Role = "cron"
	// RoleMachine is a box that hosts nothing long-running — a development VM,
	// a jump host, a build machine. It exists to be shelled into. Every other
	// role names something that serves; this is the one that does not, and
	// without it such a box has to be filed as "app" (which makes it the env's
	// Primary) or as "other" (which says nothing).
	RoleMachine Role = "machine"
	RoleOther   Role = "other"
)

// Env is one project/environment manifest — the unit of a single YAML file.
type Env struct {
	Project  string            `yaml:"project" json:"project"`
	Env      string            `yaml:"env" json:"env"`
	Owner    string            `yaml:"owner,omitempty" json:"owner,omitempty"`
	Region   string            `yaml:"region,omitempty" json:"region,omitempty"`
	Stack    string            `yaml:"stack,omitempty" json:"stack,omitempty"` // idealized-stack template name
	Machines []*Machine        `yaml:"machines,omitempty" json:"machines"`
	Services []*Service        `yaml:"services,omitempty" json:"services"`
	Jobs     []*Job            `yaml:"jobs,omitempty" json:"jobs"`
	Meta     map[string]string `yaml:"meta,omitempty" json:"meta,omitempty"`

	// Lifecycle is present only for disposable environments. Preview expiry is
	// declarative so an unattended reaper can act on reviewed policy rather
	// than guessing from provider names or PR state.
	Lifecycle *Lifecycle `yaml:"lifecycle,omitempty" json:"lifecycle,omitempty"`

	// Dev says where this project is checked out and how to drive it locally.
	// Present only on the env somebody actually works in — usually `dev`.
	Dev *Dev `yaml:"dev,omitempty" json:"dev,omitempty"`

	// SourceFile is populated by the loader; it is not read from YAML.
	SourceFile string `yaml:"-" json:"source_file,omitempty"`
}

// Lifecycle describes when and how a disposable environment is removed.
// Preview is the only lifecycle kind today; adding another kind is an explicit
// contract change rather than treating every non-prod environment as ephemeral.
type Lifecycle struct {
	Kind      string `yaml:"kind" json:"kind"`
	ExpiresAt string `yaml:"expires_at" json:"expires_at"`
	AutoReap  bool   `yaml:"auto_reap,omitempty" json:"auto_reap,omitempty"`
	Reap      *Reap  `yaml:"reap,omitempty" json:"reap,omitempty"`
}

// Reap is an exact command, never a shell fragment. Dir is relative to the
// registry root unless absolute. Credentials remain in the process environment
// and are never copied into a manifest.
type Reap struct {
	Argv []string `yaml:"argv" json:"argv"`
	Dir  string   `yaml:"dir,omitempty" json:"dir,omitempty"`
}

// Dev is the local working copy: where the repository is and how it answers the
// development contract.
//
// Deliberately thin. The registry's job is to say *where* the project is, not
// to describe how it starts — that lives in the repository's own Makefile,
// where it stays correct because the people changing the project are the people
// changing it. A registry that also encoded start commands would be a second
// place to update and the one that silently goes stale.
type Dev struct {
	// Path to the working copy, absolute or relative to the registry root. `~`
	// is expanded.
	Path string `yaml:"path" json:"path"`

	// Runner is how the contract verbs are invoked. Only "make" today, named
	// rather than assumed so a repository that genuinely cannot use make has
	// somewhere to say so.
	Runner string `yaml:"runner,omitempty" json:"runner,omitempty"`

	// Auth names the login seat an agent should ask for by default. Empty means
	// the least privileged credential stored for the project.
	Auth string `yaml:"auth,omitempty" json:"auth,omitempty"`

	// Signup is where an agent registers when it has no credential — the app's
	// own registration page. Recording it here saves the agent hunting for it,
	// and makes explicit that signing up through the front door is the intended
	// path rather than seeding a database.
	Signup string `yaml:"signup,omitempty" json:"signup,omitempty"`

	// Ports names the env vars, besides PORT, that `houseparty verify` sets to
	// a free port for each run, for example [WS_PORT].
	Ports []string `yaml:"ports,omitempty" json:"ports,omitempty"`
}

// RunnerOrDefault is the command family used to drive the contract.
func (d *Dev) RunnerOrDefault() string {
	if d == nil || d.Runner == "" {
		return "make"
	}
	return d.Runner
}

// Service is a single addressable piece of an environment: a box, a managed
// database, a cache, a worker.
type Service struct {
	Name     string        `yaml:"name" json:"name"`
	Role     Role          `yaml:"role" json:"role"`
	Provider string        `yaml:"provider,omitempty" json:"provider,omitempty"` // hetzner|vultr|render|local|fly|...
	Connect  ConnectMethod `yaml:"connect" json:"connect"`

	// Host is the MagicDNS short name (preferred), FQDN, or IP. For managed
	// services reached purely by API this may be empty.
	Host string `yaml:"host,omitempty" json:"host,omitempty"`
	// Port is the port the service itself listens on, not the one ssh uses.
	Port int `yaml:"port,omitempty" json:"port,omitempty"`
	// SSHPort selects a non-default port for ssh and tailscale-ssh.
	SSHPort int    `yaml:"ssh_port,omitempty" json:"ssh_port,omitempty"`
	User    string `yaml:"user,omitempty" json:"user,omitempty"`
	// SSHJump is the host ssh hops through to reach Host, as ssh -J takes it
	// ([user@]host[:port]). Only connect: ssh uses it.
	SSHJump string `yaml:"ssh_jump,omitempty" json:"ssh_jump,omitempty"`

	// ProviderID is the provider's own identifier (Hetzner numeric id, Render
	// srv-xxx, Vultr uuid). Used by reconcile to correlate registry <-> live.
	ProviderID string `yaml:"provider_id,omitempty" json:"provider_id,omitempty"`

	// ConnectionSecret is a pointer (never a value) to a full connection string,
	// e.g. op://vault/acme-prod/db-url or render-env://srv-xxx/DATABASE_URL.
	ConnectionSecret string `yaml:"connection_secret,omitempty" json:"connection_secret,omitempty"`
	// Secrets maps a logical name to a pointer, resolved lazily at call time. A
	// compose deploy delivers each one to the box as an env var of that name.
	Secrets map[string]string `yaml:"secrets,omitempty" json:"secrets,omitempty"`
	// Env maps an env var name to a plain value that is not a secret: a URL, a
	// bucket name, a flag. A deploy writes it to app.env beside the secrets.
	Env map[string]string `yaml:"env,omitempty" json:"env,omitempty"`

	// Tags are the Tailscale ACL tags this service's node should carry. The
	// registry is authoritative; tags are derived and pushed from here.
	Tags []string `yaml:"tags,omitempty" json:"tags,omitempty"`

	Deploy  *Deploy           `yaml:"deploy,omitempty" json:"deploy,omitempty"`
	Backups *Backups          `yaml:"backups,omitempty" json:"backups,omitempty"`
	Health  *Health           `yaml:"health,omitempty" json:"health,omitempty"`
	Source  *Source           `yaml:"source,omitempty" json:"source,omitempty"`
	Meta    map[string]string `yaml:"meta,omitempty" json:"meta,omitempty"`

	// Machine names the declared machine the service runs on. The service
	// then takes its provider and provider_id from that machine and must not
	// repeat them.
	Machine string `yaml:"machine,omitempty" json:"machine"`
	// Status is active (the default), suspended or retired.
	Status       Status `yaml:"status,omitempty" json:"status"`
	StatusReason string `yaml:"status_reason,omitempty" json:"status_reason"`
	Until        string `yaml:"until,omitempty" json:"until,omitempty"`
	// DependsOn lists the services this one needs, as project/env/service.
	DependsOn []string `yaml:"depends_on,omitempty" json:"depends_on"`
	// Logs names where the service's log lines come from when that cannot be
	// derived from the deploy.
	Logs *Logs `yaml:"logs,omitempty" json:"logs"`
	// Checks are read-only commands that can be run on the service, keyed by
	// name. They run on the service's host as its user unless they name one.
	Checks map[string]*Check `yaml:"checks,omitempty" json:"checks,omitempty"`
	// Restart is "never", which keeps restart-service from restarting this
	// service, or the drain a restart or deploy waits for (restart.go).
	Restart *Restart `yaml:"restart,omitempty" json:"restart,omitempty"`

	// composeName is the name: of the compose file the deploy ships, when the
	// registry holds that file. The loader fills it in.
	composeName string
}

// Logs selects a service's log lines. A compose deploy derives the compose
// fields (LogSelectors); a service without one may declare them.
type Logs struct {
	Unit           string `yaml:"unit,omitempty" json:"unit"`
	ComposeProject string `yaml:"compose_project,omitempty" json:"compose_project"`
	ComposeService string `yaml:"compose_service,omitempty" json:"compose_service"`
}

// MaxCheckTimeout is the longest time limit a check may declare.
const MaxCheckTimeout = 5 * time.Minute

// Check is one read-only command declared on a service.
type Check struct {
	Cmd string `yaml:"cmd" json:"cmd"`
	// Timeout is a Go duration such as 60s, at most MaxCheckTimeout.
	Timeout string `yaml:"timeout,omitempty" json:"timeout,omitempty"`
	// User runs the check as someone other than the service's user.
	User string `yaml:"user,omitempty" json:"user,omitempty"`
}

// Source ties a service to the git repository it ships from, so `provenance`
// can compare the revision actually running against the repo's latest commit.
// repo is public metadata (a git URL), never a secret.
type Source struct {
	// Repo is a canonicalizable git remote URL. It also correlates to poppy's
	// repoId (the workstation/code plane) for the provenance→poppy bridge.
	Repo string `yaml:"repo,omitempty" json:"repo,omitempty"`
	// Branch is the branch prod tracks; defaults to "main".
	Branch string `yaml:"branch,omitempty" json:"branch,omitempty"`
	// Revision pins the 40-character commit a files deploy ships instead of
	// the branch tip; it must be on Branch. provenance compares against it.
	Revision string `yaml:"revision,omitempty" json:"revision,omitempty"`
	// RevisionFrom selects how the deployed revision is read:
	// image-label | render-api | file.
	RevisionFrom string `yaml:"revision_from,omitempty" json:"revision_from,omitempty"`
	// RevisionPath is the file read for revision_from: file; defaults to
	// <deploy.path>/REVISION.
	RevisionPath string `yaml:"revision_path,omitempty" json:"revision_path,omitempty"`
	// Container names the running container inspected for revision_from:
	// image-label; defaults to the service name.
	Container string `yaml:"container,omitempty" json:"container,omitempty"`
	// Paths are the repository paths the service is built from. A merge that
	// touches none of them does not wait on this service's deploy. Empty
	// means the whole repository, or deploy.paths for a files deploy.
	Paths []string `yaml:"paths,omitempty" json:"paths,omitempty"`
}

// RevisionFrom enumerates how `provenance` reads a service's running revision.
const (
	RevisionFromRenderAPI  = "render-api"
	RevisionFromFile       = "file"
	RevisionFromImageLabel = "image-label"
)

// Deploy captures how a service ships new code.
type Deploy struct {
	Method  string            `yaml:"method" json:"method"` // compose|render|script|files
	Path    string            `yaml:"path,omitempty" json:"path,omitempty"`
	Service string            `yaml:"service,omitempty" json:"service,omitempty"` // render service id, compose service
	Command string            `yaml:"command,omitempty" json:"command,omitempty"` // for method: script
	Env     map[string]string `yaml:"env,omitempty" json:"env,omitempty"`

	// Registry is the private container registry a compose deploy logs in to
	// before it pulls.
	Registry *RegistryLogin `yaml:"registry,omitempty" json:"registry,omitempty"`
	// Files are local files a compose deploy copies into Path before compose
	// runs — typically a docker-compose.override.yml, which compose merges
	// into the stack's compose file on its own.
	Files []DeployFile `yaml:"files,omitempty" json:"files,omitempty"`
	// EnvFiles are more env files a compose deploy writes next to app.env,
	// each named by its key and holding only the listed keys of the
	// service's secrets, so a container can get a subset of them.
	EnvFiles map[string][]string `yaml:"env_files,omitempty" json:"env_files,omitempty"`
	// Migrate names the one-shot compose service that applies the service's
	// database migrations. A compose deploy runs it after the pull and before
	// it touches the running containers; a rollback never runs it.
	Migrate string `yaml:"migrate,omitempty" json:"migrate,omitempty"`

	// Checkout is the local git clone a files deploy ships from. It ships the
	// tip of origin/<source.branch> after a fetch, never the working tree.
	Checkout string `yaml:"checkout,omitempty" json:"checkout,omitempty"`
	// Paths are the git pathspecs a files deploy ships; empty ships the tree.
	Paths []string `yaml:"paths,omitempty" json:"paths,omitempty"`
	// RunAs is the user a files deploy unpacks and runs After as, through
	// sudo -n. Empty means the ssh user.
	RunAs string `yaml:"run_as,omitempty" json:"run_as,omitempty"`
	// After is a shell command a files deploy runs in Path, in a login shell,
	// once the files, REVISION and app.env are in place.
	After string `yaml:"after,omitempty" json:"after,omitempty"`
	// Prune lists paths inside Path that a files deploy deletes before it
	// unpacks, so files removed from the repository do not linger there.
	Prune []string `yaml:"prune,omitempty" json:"prune,omitempty"`

	// Retire lists absolute paths on the host that a compose or files deploy
	// deletes once it has succeeded: what an earlier way of running the
	// service left outside Path, such as old env files and units.
	Retire []string `yaml:"retire,omitempty" json:"retire,omitempty"`

	// Rollback, for compose and files deploys, probes the service's health
	// after the deploy and, when it stays unhealthy, redeploys what ran
	// before: the previous image of one compose service, or of every service
	// for a whole-stack deploy, or the previous REVISION's archive.
	Rollback bool `yaml:"rollback,omitempty" json:"rollback,omitempty"`
	// Migrations names the files in the repo that change the database, or
	// none. restore-service on a production machine needs it.
	Migrations *Migrations `yaml:"migrations,omitempty" json:"migrations,omitempty"`
}

// RegistryLogin names a container registry and the account to log in as.
// Password is a pointer, never a value.
type RegistryLogin struct {
	Host     string `yaml:"host" json:"host"`
	Username string `yaml:"username" json:"username"`
	Password string `yaml:"password" json:"password"`
}

// DeployFile is one file shipped to the box on a compose deploy.
type DeployFile struct {
	// Src is the local file, absolute or relative to the manifest's directory.
	Src string `yaml:"src" json:"src"`
	// Dest is where it lands, relative to deploy.path.
	Dest string `yaml:"dest" json:"dest"`
	// Mode is an octal permission string such as "0640"; empty means 0644.
	Mode string `yaml:"mode,omitempty" json:"mode,omitempty"`

	// LocalPath is Src resolved against the manifest's directory. Validate
	// fills it in; it is not read from YAML.
	LocalPath string `yaml:"-" json:"-"`
}

// DefaultFileMode is the mode a deploy file gets when it declares none.
const DefaultFileMode fs.FileMode = 0o644

// FileMode parses Mode, falling back to DefaultFileMode.
func (f DeployFile) FileMode() (fs.FileMode, error) {
	if f.Mode == "" {
		return DefaultFileMode, nil
	}
	m, err := strconv.ParseUint(f.Mode, 8, 32)
	if err != nil || m > 0o777 {
		return 0, fmt.Errorf("mode %q must be octal permissions between 0000 and 0777", f.Mode)
	}
	return fs.FileMode(m), nil
}

// Local is the path to read the file from: LocalPath once the manifest has
// been validated, Src before.
func (f DeployFile) Local() string {
	if f.LocalPath != "" {
		return f.LocalPath
	}
	return f.Src
}

// Backups records the backup policy for stateful services. houseparty does not
// read it at run time; the standard-web stack's on-box backup timer is set up
// to match the policy its template declares.
type Backups struct {
	Schedule  string `yaml:"schedule,omitempty" json:"schedule,omitempty"`
	Retention string `yaml:"retention,omitempty" json:"retention,omitempty"`
	Location  string `yaml:"location,omitempty" json:"location,omitempty"`
}

// Health describes how `status` probes liveness.
type Health struct {
	// HTTP endpoint (checked for 2xx), or TCP "host:port", or a shell command.
	HTTP string `yaml:"http,omitempty" json:"http,omitempty"`
	TCP  string `yaml:"tcp,omitempty" json:"tcp,omitempty"`
	Cmd  string `yaml:"cmd,omitempty" json:"cmd,omitempty"`
}

// Ref uniquely names a service within the registry.
type Ref struct {
	Project string
	Env     string
	Service string // empty means "the whole env"
}

func (r Ref) String() string {
	if r.Service == "" {
		return fmt.Sprintf("%s/%s", r.Project, r.Env)
	}
	return fmt.Sprintf("%s/%s/%s", r.Project, r.Env, r.Service)
}

// Key is the stable identity of an env used for map lookups.
func (e *Env) Key() string { return e.Project + "/" + e.Env }

// Find returns the named service within the env, or nil.
func (e *Env) Find(name string) *Service {
	for _, s := range e.Services {
		if s.Name == name {
			return s
		}
	}
	return nil
}

// Primary returns the service `join <project> <env>` connects to when no
// service is named, in descending order of "what did they probably mean":
// what serves traffic, then a plain machine, then anything with a host.
func (e *Env) Primary() *Service {
	for _, s := range e.Services {
		if (s.Role == RoleApp || s.Role == RoleProxy) && s.Host != "" {
			return s
		}
	}
	// A machine hosts nothing, so it never outranks what does — but it exists
	// to be shelled into, which beats falling through to a managed database
	// that only opens a client.
	for _, s := range e.Services {
		if s.Role == RoleMachine && s.Host != "" {
			return s
		}
	}
	for _, s := range e.Services {
		if s.Host != "" {
			return s
		}
	}
	if len(e.Services) > 0 {
		return e.Services[0]
	}
	return nil
}

// Shellable reports whether join can drop into an interactive shell on the
// service (as opposed to a database/cache client).
func (s *Service) Shellable() bool {
	switch s.Connect {
	case ConnectTailscaleSSH, ConnectSSH, ConnectRenderSSH:
		return true
	default:
		return false
	}
}
