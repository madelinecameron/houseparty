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
)

var cmdRegister = &Command{
	Name:  "register",
	Args:  "[flags]",
	Short: "Add a new service to the registry",
	Long: `Register a service into the registry. Fully flag-driven so agents can
call it non-interactively; missing required fields are prompted for on a TTY.

  houseparty register --project acme --env prod --service web \
      --role app --provider hetzner --connect tailscale-ssh --host acme-prod-web

Add the service to <registry>/<project>/<env>.yaml and review the Git diff.
To change an existing service, edit and review its YAML directly.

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
  --tags           comma-separated Tailscale tags`,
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
	)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("unexpected register arguments: %q", fs.Args())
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

	result, err := registry.AddServices(ctx.Cfg.RegistryPath, *project, *env, svc)
	if err != nil {
		return err
	}
	if len(result.Existing) != 0 {
		return fmt.Errorf("service %q already exists. Edit and review %s directly", svc.Name, result.Path)
	}

	verb := "updated"
	if result.Created {
		verb = "created"
	}
	fmt.Fprintln(ctx.Out, ui.OK(fmt.Sprintf("%s %s (%s/%s/%s)", verb, relPath(ctx.Cfg.RegistryPath, result.Path), *project, *env, svc.Name)))
	fmt.Fprintf(ctx.Out, "%s houseparty find %s %s %s\n", ui.Dim("→"), *project, *env, svc.Name)
	if len(svc.Tags) > 0 {
		fmt.Fprintf(ctx.Out, "%s houseparty tags %s %s   %s\n", ui.Dim("→"), *project, *env, ui.Dim("(apply Tailscale tags)"))
	}
	return nil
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
