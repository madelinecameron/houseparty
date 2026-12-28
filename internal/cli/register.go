package cli

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/ui"
	"gopkg.in/yaml.v3"
)

var cmdRegister = &Command{
	Name:  "register",
	Args:  "[flags]",
	Short: "Add or update a service in the registry",
	Long: `Register a service into the registry. Fully flag-driven so agents can
call it non-interactively; missing required fields are prompted for on a TTY.

  houseparty register --project acme --env prod --service web \
      --role app --provider hetzner --connect tailscale-ssh --host acme-prod-web

If the project/env manifest exists, the service is added (or replaced by name);
otherwise a new manifest is created at <registry>/<project>/<env>.yaml.

Flags:
  --project        project name (required)
  --env            environment name (required)
  --service        service name (required)
  --role           app|worker|postgres|redis|proxy|cron|machine|other  (default: app)
  --provider       hetzner|vultr|render|local|...
  --connect        tailscale-ssh|ssh|render-ssh|provider-api  (default: tailscale-ssh)
  --host           MagicDNS name / FQDN / IP
  --port           port
  --provider-id    provider-native id (hetzner id, render srv-...)
  --conn-secret    pointer to a connection string (op://, render-env://, ...)
  --tags           comma-separated Tailscale tags
  --force          overwrite an existing service of the same name without prompt`,
	Run: runRegister,
}

func runRegister(ctx *Context, args []string) error {
	fs := flag.NewFlagSet("register", flag.ContinueOnError)
	fs.SetOutput(ctx.Err)
	var (
		project    = fs.String("project", "", "")
		env        = fs.String("env", "", "")
		service    = fs.String("service", "", "")
		role       = fs.String("role", "app", "")
		provider   = fs.String("provider", "", "")
		connect    = fs.String("connect", "tailscale-ssh", "")
		host       = fs.String("host", "", "")
		port       = fs.Int("port", 0, "")
		providerID = fs.String("provider-id", "", "")
		connSecret = fs.String("conn-secret", "", "")
		tagsCSV    = fs.String("tags", "", "")
		force      = fs.Bool("force", false, "")
	)
	if err := fs.Parse(args); err != nil {
		return err
	}

	interactive := isTTY()
	*project = promptIfEmpty(ctx, interactive, "project", *project)
	*env = promptIfEmpty(ctx, interactive, "env", *env)
	*service = promptIfEmpty(ctx, interactive, "service", *service)
	if *project == "" || *env == "" || *service == "" {
		return fmt.Errorf("--project, --env, and --service are required")
	}

	svc := &registry.Service{
		Name:             *service,
		Role:             registry.Role(*role),
		Provider:         *provider,
		Connect:          registry.ConnectMethod(*connect),
		Host:             *host,
		Port:             *port,
		ProviderID:       *providerID,
		ConnectionSecret: *connSecret,
	}
	if *tagsCSV != "" {
		for _, t := range strings.Split(*tagsCSV, ",") {
			if t = strings.TrimSpace(t); t != "" {
				svc.Tags = append(svc.Tags, t)
			}
		}
	}

	path := filepath.Join(ctx.Cfg.RegistryPath, *project, *env+".yaml")
	e, existed, err := loadOrNewEnv(path, *project, *env)
	if err != nil {
		return err
	}
	if existing := e.Find(svc.Name); existing != nil && !*force {
		if !interactive || !confirm(ctx, fmt.Sprintf("service %q already exists in %s/%s — overwrite?", svc.Name, *project, *env)) {
			return fmt.Errorf("service %q already exists (use --force to overwrite)", svc.Name)
		}
	}
	upsertService(e, svc)

	if err := e.Validate(); err != nil {
		return fmt.Errorf("resulting manifest is invalid: %w", err)
	}
	if err := writeEnv(path, e); err != nil {
		return err
	}

	verb := "created"
	if existed {
		verb = "updated"
	}
	fmt.Fprintln(ctx.Out, ui.OK(fmt.Sprintf("%s %s (%s/%s/%s)", verb, relPath(ctx.Cfg.RegistryPath, path), *project, *env, svc.Name)))
	fmt.Fprintf(ctx.Out, "%s houseparty find %s %s %s\n", ui.Dim("→"), *project, *env, svc.Name)
	if len(svc.Tags) > 0 {
		fmt.Fprintf(ctx.Out, "%s houseparty tags %s %s   %s\n", ui.Dim("→"), *project, *env, ui.Dim("(apply Tailscale tags)"))
	}
	return nil
}

func loadOrNewEnv(path, project, env string) (*registry.Env, bool, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		if os.IsNotExist(err) {
			return &registry.Env{Project: project, Env: env, SourceFile: path}, false, nil
		}
		return nil, false, err
	}
	var e registry.Env
	if err := yaml.Unmarshal(data, &e); err != nil {
		return nil, false, fmt.Errorf("parse existing %s: %w", path, err)
	}
	e.SourceFile = path
	if e.Project == "" {
		e.Project = project
	}
	if e.Env == "" {
		e.Env = env
	}
	return &e, true, nil
}

func upsertService(e *registry.Env, svc *registry.Service) {
	for i, s := range e.Services {
		if s.Name == svc.Name {
			e.Services[i] = svc
			return
		}
	}
	e.Services = append(e.Services, svc)
}

func writeEnv(path string, e *registry.Env) error {
	data, err := marshalEnv(e)
	if err != nil {
		return err
	}
	return writeManifest(path, data)
}

func marshalEnv(e *registry.Env) ([]byte, error) {
	// Do not serialize the loader-populated SourceFile.
	src := e.SourceFile
	e.SourceFile = ""
	data, err := yaml.Marshal(e)
	e.SourceFile = src
	if err != nil {
		return nil, err
	}
	header := "# Managed by houseparty. Secrets are pointers, never values.\n"
	return append([]byte(header), data...), nil
}

func writeManifest(path string, data []byte) error {
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return err
	}
	return os.WriteFile(path, data, 0o644)
}

func relPath(root, path string) string {
	if rel, err := filepath.Rel(root, path); err == nil {
		return rel
	}
	return path
}

func isTTY() bool {
	fi, err := os.Stdin.Stat()
	return err == nil && fi.Mode()&os.ModeCharDevice != 0
}

func promptIfEmpty(ctx *Context, interactive bool, label, val string) string {
	if val != "" || !interactive {
		return val
	}
	fmt.Fprintf(ctx.Err, "%s: ", label)
	sc := bufio.NewScanner(os.Stdin)
	if sc.Scan() {
		return strings.TrimSpace(sc.Text())
	}
	return ""
}

func confirm(ctx *Context, q string) bool {
	fmt.Fprintf(ctx.Err, "%s [y/N] ", q)
	sc := bufio.NewScanner(os.Stdin)
	if sc.Scan() {
		a := strings.ToLower(strings.TrimSpace(sc.Text()))
		return a == "y" || a == "yes"
	}
	return false
}
