// Package deploy plans how a service ships new code. Like connect, it builds a
// command (argv + working dir + env) without executing, so deploys can be shown
// with --dry-run and unit-tested.
package deploy

import (
	"fmt"
	"io/fs"
	"maps"
	"slices"
	"strings"

	"github.com/madelinecameron/houseparty/internal/connect"
	"github.com/madelinecameron/houseparty/internal/registry"
)

// Plan is a deploy command to run.
type Plan struct {
	Argv   []string
	Dir    string            // working directory, "" = current
	Env    map[string]string // extra env vars
	Remote *registry.Service // set when the deploy runs over ssh on a box
	Note   string
	// AppEnv maps env var names to secret pointers. When set, the remote
	// command first replaces app.env with their resolved values, read from its
	// stdin (see RenderAppEnv) so no value is ever part of an argv.
	AppEnv map[string]string
	// AppEnvPlain maps env var names to plain values, written to app.env as
	// they are, in one sorted list with the resolved AppEnv values.
	AppEnvPlain map[string]string
	// EnvFiles are written after app.env, in name order, each holding only
	// its listed keys of AppEnv and AppEnvPlain.
	EnvFiles map[string][]string
	// Files are copied into Dir before compose runs, after app.env.
	Files []File
	// Login, when set, is the registry the remote command logs in to before
	// the pre-flight, with the resolved password read from stdin.
	Login *registry.RegistryLogin
	// Archive, for a files deploy, is fetched before the deploy and sent on
	// stdin ahead of everything else.
	Archive *Archive
}

// File is one local file a compose deploy writes on the box.
type File struct {
	Local string // path on this machine
	Dest  string // relative to Plan.Dir
	Mode  fs.FileMode
}

// Build returns the deploy plan for a service, or an error if it declares none.
func Build(svc *registry.Service) (*Plan, error) {
	d := svc.Deploy
	if d == nil {
		return nil, fmt.Errorf("service %q has no deploy config", svc.Name)
	}
	switch d.Method {
	case "compose":
		if !svc.Shellable() {
			return nil, fmt.Errorf("service %q needs an SSH connection for a compose deploy", svc.Name)
		}
		if _, err := connect.Build(svc, connect.Options{}); err != nil {
			return nil, err
		}
		// docker compose pull + up -d, executed on the target box via ssh. When
		// deploy.service names a compose service, only that container is pulled and
		// recreated — several registry services usually share one compose file.
		target, note := "", fmt.Sprintf("whole stack for %s", svc.Name)
		if d.Service != "" {
			target = " " + d.Service
			note = fmt.Sprintf("compose service %s", d.Service)
		}
		if d.Migrate != "" {
			note += ", after " + d.Migrate
		}
		// The steps run in the order RenderStdin writes their frames: app.env
		// and the files first, so the pre-flight reads them; the login before
		// the pre-flight, which already resolves private images.
		var cmd strings.Builder
		if hasAppEnv(svc) {
			cmd.WriteString(writeAppEnvCommand(d.Path))
		}
		for _, name := range slices.Sorted(maps.Keys(d.EnvFiles)) {
			cmd.WriteString(writeFileCommand(name, 0o600, joinDir(d.Path, name)))
		}
		var files []File
		for _, f := range d.Files {
			mode, err := f.FileMode()
			if err != nil {
				return nil, fmt.Errorf("service %q: deploy file %s: %w", svc.Name, f.Dest, err)
			}
			files = append(files, File{Local: f.Local(), Dest: f.Dest, Mode: mode})
			cmd.WriteString(writeFileCommand(f.Dest, mode, joinDir(d.Path, f.Dest)))
		}
		if r := d.Registry; r != nil {
			cmd.WriteString(loginCommand(r.Host, r.Username))
		}
		cmd.WriteString(composeCommand(target, d.Migrate, d.Path))
		return &Plan{
			Argv:        []string{"sh", "-c", cmd.String()},
			Dir:         d.Path,
			Remote:      svc,
			Note:        fmt.Sprintf("docker compose up -d (%s) on %s", note, svc.Host),
			AppEnv:      svc.Secrets,
			AppEnvPlain: svc.Env,
			EnvFiles:    d.EnvFiles,
			Files:       files,
			Login:       d.Registry,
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
	case "files":
		return buildFiles(svc)
	default:
		return nil, fmt.Errorf("service %q: unknown deploy method %q (compose|render|script|files)", svc.Name, d.Method)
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
// `--no-recreate` keeps the pre-flight from needing the new image. Without it,
// the dry run recreates any container whose image tag changed and looks that
// image up locally; the pull has not happened yet, so on Docker Engine 29.9
// with Compose v5.6.0 it fails with "No such image" on every release that
// changes a tag. The empty-image check is a project-load error and happens
// before any container is considered, so it still fires.
//
// `--no-deps` keeps the dry run from waiting on depends_on. With
// `condition: service_completed_successfully` and Compose v5.3.1, the dry run
// hangs when the one-shot container has never been created, and exits 1 when
// its last run failed, so one bad run would block every later deploy. With
// --no-deps both pass and an empty image still fails. The real `up -d` still
// starts and waits for them.
//
// A whole-stack deploy names no service, so every service is a target of
// the dry run and --no-deps does not help: on a fresh stack it still waits
// on the one-shot forever (Compose v5.3.1). It checks with `config --quiet`
// instead. That misses only profiled services, and a whole-stack `up` does
// not start those, while it does fail on an empty image in any service it
// starts.
//
// Deliberately generic: it never assumes the stack, only that a compose project
// which will not load cannot be deployed.
func composeCommand(target, migrate, dir string) string {
	envPath := ".env"
	if dir != "" {
		envPath = dir + "/.env"
	}
	subject := "this stack"
	check := "docker compose config --quiet"
	if target != "" {
		subject = strings.TrimSpace(target)
		check = "docker compose up --dry-run --no-recreate --no-deps -d" + target + " >/dev/null"
	}
	return fmt.Sprintf(
		"%s || { "+
			"echo \"deploy aborted: compose cannot start %s (error above)\" >&2; "+
			"echo \"a variable it needs is read from %s — check that it is set\" >&2; "+
			"exit 1; }; "+
			"docker compose pull%s && %sdocker compose up -d%s",
		check, subject, envPath, target, migrateCommand(migrate), target)
}

// migrateCommand runs the one-shot migrate service on the image the deploy is
// about to start, or is empty without one.
//
// It is a step of its own, not a depends_on of the app, because `up` removes
// the app's old container before it starts what the app depends on: a failed
// migration would then leave nothing running. Here the old version still
// serves while the migration runs, and keeps serving when it fails.
//
// The explicit pull is for a migrate service behind a profile, which a
// whole-stack pull skips.
func migrateCommand(service string) string {
	if service == "" {
		return ""
	}
	return fmt.Sprintf(
		"docker compose pull %[1]s && "+
			"{ docker compose run --rm -T %[1]s </dev/null || { "+
			"echo \"deploy aborted: %[1]s failed (error above); the running version was not changed\" >&2; "+
			"exit 1; }; } && ",
		service)
}

// joinDir is name as it appears on the box, for messages.
func joinDir(dir, name string) string {
	if dir == "" {
		return name
	}
	return dir + "/" + name
}

// DestPath is where f lands on the box.
func (p *Plan) DestPath(f File) string { return joinDir(p.Dir, f.Dest) }

// ComposeUpCommand is the pre-flight, pull and recreate of a compose deploy,
// to run in deploy.path, without app.env, the files or the login.
func ComposeUpCommand(svc *registry.Service) string {
	d := svc.Deploy
	target := ""
	if d.Service != "" {
		target = " " + d.Service
	}
	return composeCommand(target, d.Migrate, d.Path)
}
