package cli

import (
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/madelinecameron/houseparty/internal/providers"
	"github.com/madelinecameron/houseparty/internal/stack"
	"github.com/madelinecameron/houseparty/internal/ui"
)

var cmdInit = &Command{
	Name:  "init",
	Args:  "<project> <env> [flags]",
	Short: "Scaffold (and optionally provision) the idealized stack for an env",
	Long: `Render an idealized-stack template into a cloud-init bootstrap script, the
docker-compose file the box will run, and a registry manifest — so a new
environment is find-able and join-able the moment it boots.

By default init is offline: it writes the bootstrap script + compose file +
manifest and prints next steps. Add --provision <provider> to actually create the
box (hetzner, vultr) with the bootstrap injected as cloud-init and Tailscale
auto-join.

  houseparty init acme staging
  houseparty init acme prod --provision hetzner --server-type cx22 --location nbg1
  houseparty init acme prod --provision vultr --server-type vc2-1c-2gb --location ewr

Flags:
  --stack NAME        stack template (default: standard-web)
  --host NAME         MagicDNS short name for the box (default: <project>-<env>-web)
  --provision PROV    create the box now (hetzner|vultr)
  --server-type T     provider server type (hetzner: cx22, vultr: vc2-1c-2gb)
  --location L        provider location (hetzner: nbg1, vultr: ewr)
  --image IMG         base image (default: ubuntu-24.04; vultr also takes an os_id)
  --ts-authkey KEY    Tailscale auth key (or env TS_AUTHKEY); required to provision
  --ssh-key ID        provider SSH key id/name to inject (repeatable, comma-ok)
  --out DIR           where the bootstrap + compose files are written (default: ./.houseparty/init)
  --force             overwrite an existing manifest`,
	Run: runInit,
}

func runInit(ctx *Context, args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	fs.SetOutput(ctx.Err)
	var (
		stackName  = fs.String("stack", "standard-web", "")
		host       = fs.String("host", "", "")
		provision  = fs.String("provision", "", "")
		serverType = fs.String("server-type", "", "")
		location   = fs.String("location", "", "")
		image      = fs.String("image", "", "")
		tsAuthKey  = fs.String("ts-authkey", "", "")
		sshKeyCSV  = fs.String("ssh-key", "", "")
		outDir     = fs.String("out", "", "")
		force      = fs.Bool("force", false, "")
	)
	// Separate positionals from flags (positionals must come first here).
	pos, flags := leadingPositionals(args)
	if err := fs.Parse(flags); err != nil {
		return err
	}
	if len(pos) < 2 {
		return fmt.Errorf("usage: houseparty init <project> <env> [flags]")
	}
	project, env := pos[0], pos[1]

	if *host == "" {
		*host = fmt.Sprintf("%s-%s-web", project, env)
	}
	if *outDir == "" {
		*outDir = filepath.Join(".houseparty", "init")
	}
	if *tsAuthKey == "" {
		*tsAuthKey = os.Getenv("TS_AUTHKEY")
	}

	st, err := stack.Load(*stackName, ctx.Cfg.StackDir)
	if err != nil {
		return err
	}

	tags := collectTags(st, project, env)
	authKeyForRender := *tsAuthKey
	if authKeyForRender == "" {
		authKeyForRender = "${TS_AUTHKEY}" // leave a placeholder in the written script
	}
	rendered, err := st.Render(stack.Vars{
		Project:   project,
		Env:       env,
		Hostname:  *host,
		TSAuthKey: authKeyForRender,
		TSTags:    strings.Join(tags, ","),
	})
	if err != nil {
		return err
	}
	rendered.Env.Owner = ctx.Cfg.DefaultSSHUser

	// Write the bootstrap script and, when the stack declares one, the compose
	// file it installs — reviewable on its own before any box exists.
	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		return err
	}
	scriptPath := filepath.Join(*outDir, fmt.Sprintf("%s-%s-bootstrap.sh", project, env))
	if err := os.WriteFile(scriptPath, []byte(rendered.Bootstrap), 0o755); err != nil {
		return err
	}
	fmt.Fprintln(ctx.Out, ui.OK("wrote bootstrap "+scriptPath))

	var composePath string
	if strings.TrimSpace(rendered.Compose) != "" {
		composePath = filepath.Join(*outDir, fmt.Sprintf("%s-%s-docker-compose.yml", project, env))
		if err := os.WriteFile(composePath, []byte(rendered.Compose), 0o644); err != nil {
			return err
		}
		fmt.Fprintln(ctx.Out, ui.OK("wrote compose "+composePath))
	}

	// Write the manifest.
	manifestPath := filepath.Join(ctx.Cfg.RegistryPath, project, env+".yaml")
	if _, err := os.Stat(manifestPath); err == nil && !*force {
		fmt.Fprintln(ctx.Out, ui.Warn("manifest exists, not overwriting: "+manifestPath+" (use --force)"))
	} else {
		for _, s := range rendered.Env.Services {
			if s.Provider == "" && *provision != "" {
				s.Provider = *provision
			}
		}
		if err := writeEnv(manifestPath, rendered.Env); err != nil {
			return err
		}
		fmt.Fprintln(ctx.Out, ui.OK("wrote manifest "+relPath(ctx.Cfg.RegistryPath, manifestPath)))
	}

	if *provision == "" {
		printInitNextSteps(ctx, project, env, *host, scriptPath, composePath, tags)
		return nil
	}

	return doProvision(ctx, *provision, provisionArgs{
		project: project, env: env, host: *host,
		serverType: *serverType, location: *location, image: *image,
		authKey: *tsAuthKey, sshKeys: splitCSV(*sshKeyCSV),
		bootstrap: rendered.Bootstrap, manifestPath: manifestPath,
	})
}

type provisionArgs struct {
	project, env, host          string
	serverType, location, image string
	authKey                     string
	sshKeys                     []string
	bootstrap                   string
	manifestPath                string
}

func doProvision(ctx *Context, provName string, a provisionArgs) error {
	if a.authKey == "" {
		return fmt.Errorf("provisioning needs a Tailscale auth key: pass --ts-authkey or set TS_AUTHKEY")
	}
	def, canProvision := providers.ProvisionDefaults(provName)
	if !canProvision {
		return fmt.Errorf("provider %q cannot provision (supported: hetzner, vultr)", provName)
	}
	// A dry run describes the box without touching the API, so it must not
	// require a token the operator only needs for the real thing.
	if ctx.DryRun {
		fmt.Fprintf(ctx.Out, "would create %s box %q (type=%s location=%s image=%s) with cloud-init bootstrap\n",
			provName, a.host, orVal(a.serverType, def.ServerType), orVal(a.location, def.Location), orVal(a.image, def.Image))
		return nil
	}

	active, _ := providers.Detected()
	var prov providers.Provisioner
	for _, p := range active {
		if p.Name() == provName {
			if pr, ok := p.(providers.Provisioner); ok {
				prov = pr
			}
		}
	}
	if prov == nil {
		return fmt.Errorf("provider %q has no credentials in the environment (set %s)", provName, tokenEnvFor(provName))
	}

	fmt.Fprintf(ctx.Err, "%s\n", ui.Info(fmt.Sprintf("creating %s box %q…", provName, a.host)))
	res, err := prov.Provision(providers.ProvisionOpts{
		Name:       a.host,
		ServerType: a.serverType,
		Location:   a.location,
		Image:      a.image,
		UserData:   a.bootstrap,
		SSHKeyIDs:  a.sshKeys,
	})
	if err != nil {
		return err
	}
	fmt.Fprintln(ctx.Out, ui.OK(fmt.Sprintf("created %s server id=%s ip=%s", res.Provider, res.ID, orDash(res.IPv4))))

	// Record the provider id back into the manifest so reconcile can track it.
	if e, _, err := loadOrNewEnv(a.manifestPath, a.project, a.env); err == nil {
		if s := e.Primary(); s != nil {
			s.ProviderID = res.ID
			s.Provider = provName
			_ = writeEnv(a.manifestPath, e)
		}
	}
	fmt.Fprintln(ctx.Out)
	fmt.Fprintln(ctx.Out, ui.Dim("the box is booting and joining your tailnet; give it a minute, then:"))
	fmt.Fprintf(ctx.Out, "  houseparty status %s %s\n", a.project, a.env)
	fmt.Fprintf(ctx.Out, "  houseparty join %s %s\n", a.project, a.env)
	return nil
}

func printInitNextSteps(ctx *Context, project, env, host, scriptPath, composePath string, tags []string) {
	w := ctx.Out
	fmt.Fprintln(w)
	fmt.Fprintln(w, ui.Bold("Next steps"))
	if composePath != "" {
		fmt.Fprintf(w, "  1. Review what the box will run: %s\n", composePath)
		fmt.Fprintf(w, "     …and how it gets there: %s\n", scriptPath)
	} else {
		fmt.Fprintf(w, "  1. Review the bootstrap: %s\n", scriptPath)
	}
	fmt.Fprintf(w, "  2. Provision automatically:  houseparty init %s %s --provision hetzner --ts-authkey <key>\n", project, env)
	fmt.Fprintf(w, "     (or --provision vultr) …or run the bootstrap yourself on any fresh Ubuntu box.\n")
	fmt.Fprintf(w, "  3. Ensure your ACL owns these tags: %s\n", strings.Join(tags, ", "))
	fmt.Fprintf(w, "     houseparty tags %s %s\n", project, env)
}

// collectTags returns the union of tags declared across the stack's services.
func collectTags(st *stack.Stack, project, env string) []string {
	repl := strings.NewReplacer("${project}", project, "${env}", env)
	seen := map[string]bool{}
	var tags []string
	for _, s := range st.Services {
		for _, t := range s.Tags {
			tt := repl.Replace(t)
			if !seen[tt] {
				seen[tt] = true
				tags = append(tags, tt)
			}
		}
	}
	sort.Strings(tags)
	return tags
}

// leadingPositionals splits args into the positionals before the first flag and
// the remaining flag args.
func leadingPositionals(args []string) (pos, flags []string) {
	i := 0
	for i < len(args) && !strings.HasPrefix(args[i], "-") {
		i++
	}
	return args[:i], args[i:]
}

func splitCSV(s string) []string {
	if s == "" {
		return nil
	}
	var out []string
	for _, p := range strings.Split(s, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

func orVal(v, def string) string {
	if v == "" {
		return def
	}
	return v
}

// tokenEnvFor names the environment variable providers.Detected reads for a
// provider, so a missing credential says exactly what to set.
func tokenEnvFor(prov string) string {
	switch prov {
	case "hetzner":
		return "HETZNER_TOKEN"
	case "vultr":
		return "VULTR_API_KEY"
	case "render":
		return "RENDER_API_KEY"
	default:
		return "the provider's token env var"
	}
}
