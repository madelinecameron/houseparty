package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/madelinecameron/houseparty/internal/providers"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/secrets"
	"github.com/madelinecameron/houseparty/internal/stack"
	"github.com/madelinecameron/houseparty/internal/tskey"
	"github.com/madelinecameron/houseparty/internal/ui"
)

var cmdInit = &Command{
	Name:  "init",
	Args:  "<project> <env> [flags]",
	Short: "Scaffold (and optionally provision) the idealized stack for an env",
	Long: `Render an idealized-stack template into a cloud-init bootstrap script, the
docker-compose file the box will run, and a registry manifest — so a new
environment is find-able and join-able the moment it boots.

Use --dry-run to preview the files and any provisioning without writing them.
By default init writes the bootstrap script, Compose file and manifest locally.
For manual setup, set TS_AUTHKEY on the target before running the script.
With --provision, only the bootstrap sent to the server gets the key.

The provider key comes from HETZNER_TOKEN or VULTR_API_KEY, then Vault:
vault://secret/infra/hetzner#api_key or vault://secret/infra/vultr#api_key.
The Clawband gateway only reads inventory, so it never supplies the key.
Proxmox reads only its PVE_* settings.

  houseparty init acme staging
  houseparty init acme prod --provision hetzner --server-type cx22 --location nbg1
  houseparty init acme prod --provision vultr --server-type vc2-1c-2gb --location ewr
  houseparty init acme prod --provision proxmox --template ubuntu-service --server-type 2c-4g

On hetzner and vultr the bootstrap is injected as cloud-init user-data. Proxmox
has no API that writes a cloud-init snippet, so there it clones a template, boots
it, and runs the same bootstrap over SSH — which also keeps the Tailscale auth
key off the hypervisor's disk. That needs an SSH public key to inject (--ssh-key,
defaulting to your usual identity) and a template with qemu-guest-agent.

Flags:
  --stack NAME        stack template (default: standard-web)
  --host NAME         MagicDNS short name for the box (default: <project>-<env>-web)
  --provision PROV    create the box now (hetzner|vultr|proxmox)
  --server-type T     size (hetzner: cx22, vultr: vc2-1c-2gb, proxmox: 2c-4g or 2c-4g-40)
  --location L        provider location (hetzner: nbg1, vultr: ewr, proxmox: the node)
  --image IMG         base image (default: ubuntu-24.04; vultr also takes an os_id)
  --ts-authkey KEY    Tailscale auth key (or env TS_AUTHKEY). Without one, provisioning
                      mints a single-use key for the box's tags from the OAuth
                      client at $HOUSEPARTY_TS_OAUTH (default vault://secret/infra/tailscale)
  --ssh-key ID        SSH key to inject: a provider key id, or on proxmox a .pub path
  --out DIR           where the bootstrap + compose files are written (default: ./.houseparty/init)
  --force             overwrite an existing manifest
  --class CLASS       with --provision, declare the new box in the manifest's machines:
                      list with this class (production|internal|infra|ci|dev|home).
                      Default: dev for a stack whose only service is a machine (devbox)

With --provision and a class, init declares the box once it exists: a machines:
entry with the provider id, and the stack's services pointed at it with machine:.
A manifest that exists is not overwritten. The machine, and for a machine stack a
role: machine service named after the host, are appended to it, so several
identical boxes can share one manifest:

  houseparty init acme dev --stack devbox --provision proxmox --host acme-dev

Proxmox only:
  --template REF      template name or vmid to clone (or env HOUSEPARTY_PVE_TEMPLATE)
  --ssh-user USER     cloud-init user the bootstrap runs as (default: root)
  --full-clone        independent copy rather than a linked clone tied to the template
  --storage NAME      target storage for a full clone
  --no-bootstrap      create and boot the box, but leave the bootstrap to you`,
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
		class      = fs.String("class", "", "")

		template    = fs.String("template", "", "")
		sshUser     = fs.String("ssh-user", "", "")
		fullClone   = fs.Bool("full-clone", false, "")
		storage     = fs.String("storage", "", "")
		noBootstrap = fs.Bool("no-bootstrap", false, "")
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

	if *outDir == "" {
		*outDir = filepath.Join(".houseparty", "init")
	}

	st, err := stack.Load(*stackName, ctx.Cfg.StackDir)
	if err != nil {
		return err
	}
	if *host == "" {
		*host = fmt.Sprintf("%s-%s-%s", project, env, hostSuffix(st))
	}

	tags := collectTags(st, project, env)
	vars := stack.Vars{
		Project:   project,
		Env:       env,
		Hostname:  *host,
		TSAuthKey: "${TS_AUTHKEY:-}",
		TSTags:    strings.Join(tags, ","),
	}
	rendered, err := st.Render(vars)
	if err != nil {
		return err
	}
	rendered.Env.Owner = ctx.Cfg.DefaultSSHUser

	writeArtifact := func(label, suffix, content string, mode os.FileMode) (string, error) {
		if strings.TrimSpace(content) == "" {
			return "", nil
		}
		path := filepath.Join(*outDir, project+"-"+env+"-"+suffix)
		if ctx.DryRun {
			fmt.Fprintf(ctx.Out, "would write %s %s\n", label, path)
			return path, nil
		}
		if err := writeInitFile(path, content, mode); err != nil {
			return "", err
		}
		fmt.Fprintln(ctx.Out, ui.OK("wrote "+label+" "+path))
		return path, nil
	}
	scriptPath, err := writeArtifact("bootstrap", "bootstrap.sh", rendered.Bootstrap, 0o700)
	if err != nil {
		return err
	}
	composePath, err := writeArtifact("compose", "docker-compose.yml", rendered.Compose, 0o644)
	if err != nil {
		return err
	}
	backupPath, err := writeArtifact("backup installer", "backup.sh", rendered.Backup, 0o755)
	if err != nil {
		return err
	}

	manifestPath := filepath.Join(ctx.Cfg.RegistryPath, project, env+".yaml")
	if *provision != "" && *class == "" && hostSuffix(st) == "machine" {
		*class = "dev"
	}

	// A box that will be declared as a machine is written to the manifest
	// after it exists, with its id. Before anything is built, make sure that
	// write will succeed and that the name is not taken.
	var declare func(id string) ([]byte, error)
	if *provision != "" && *class != "" {
		if where, err := machineDeclared(ctx.Cfg.RegistryPath, *host); err != nil {
			return err
		} else if where != "" {
			return fmt.Errorf("machine %q is already declared in %s; pick another --host", *host, where)
		}
		declare = func(id string) ([]byte, error) {
			m := registry.Machine{Name: *host, Class: *class, Provider: *provision, ProviderID: id}
			return declareMachine(manifestPath, rendered.Env, m, *force)
		}
		if _, err := declare("<" + *provision + " id>"); err != nil {
			return err
		}
	} else if _, err := os.Stat(manifestPath); err == nil && !*force {
		fmt.Fprintln(ctx.Out, ui.Warn("manifest exists, not overwriting: "+manifestPath+" (use --force)"))
	} else {
		for _, s := range rendered.Env.Services {
			if s.Provider == "" && *provision != "" {
				s.Provider = *provision
			}
		}
		data, err := marshalEnv(rendered.Env)
		if err != nil {
			return err
		}
		rel := relPath(ctx.Cfg.RegistryPath, manifestPath)
		if ctx.DryRun {
			fmt.Fprintf(ctx.Out, "would write %s:\n%s", rel, data)
		} else {
			if err := writeManifest(manifestPath, data); err != nil {
				return err
			}
			fmt.Fprintln(ctx.Out, ui.OK("wrote manifest "+rel))
		}
	}

	if *provision == "" {
		if !ctx.DryRun {
			printInitNextSteps(ctx, project, env, *host, scriptPath, composePath, backupPath, rendered.Env.Primary().Name, tags)
		}
		return nil
	}

	skipBootstrap := *provision == "proxmox" && *noBootstrap
	if *tsAuthKey == "" && !ctx.DryRun && !skipBootstrap {
		*tsAuthKey = os.Getenv("TS_AUTHKEY")
	}
	return doProvision(ctx, *provision, provisionArgs{
		project: project, env: env, host: *host,
		serverType: *serverType, location: *location, image: *image,
		authKey: *tsAuthKey, tags: tags, sshKeys: splitCSV(*sshKeyCSV),
		manifestPath: manifestPath, declare: declare, registryPath: ctx.Cfg.RegistryPath,
		renderWithKey: func(key string) (string, error) {
			v := vars
			v.TSAuthKey = key
			r, err := st.Render(v)
			if err != nil {
				return "", err
			}
			return r.Bootstrap, nil
		},
		proxmox: providers.ProxmoxProvisionOpts{
			Template:      *template,
			SSHUser:       *sshUser,
			Full:          *fullClone,
			Storage:       *storage,
			SkipBootstrap: skipBootstrap,
			BootstrapPath: scriptPath,
		},
	})
}

func writeInitFile(path, content string, mode os.FileMode) error {
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if mode != 0o700 {
		return os.WriteFile(path, []byte(content), mode)
	}
	// Replace even an existing bootstrap with a fresh, owner-only file.
	f, err := os.CreateTemp(dir, ".init-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err := f.WriteString(content); err != nil {
		f.Close()
		return err
	}
	if err := f.Chmod(mode); err != nil {
		f.Close()
		return err
	}
	if err := f.Close(); err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}

type provisionArgs struct {
	project, env, host          string
	serverType, location, image string
	authKey                     string
	tags                        []string
	sshKeys                     []string
	bootstrap                   string
	manifestPath                string
	registryPath                string
	// declare returns the manifest with the new box declared as a machine
	// with this provider id. Nil means the box is recorded on the primary
	// service instead.
	declare func(id string) ([]byte, error)
	proxmox providers.ProxmoxProvisionOpts
	// Only the provider receives a bootstrap rendered with a live key.
	renderWithKey func(key string) (string, error)
}

// mintAuthKey is a var so tests can stand in for the tailnet.
var mintAuthKey = func(tags []string, host string) (string, error) {
	ptr := os.Getenv("HOUSEPARTY_TS_OAUTH")
	if ptr == "" {
		ptr = "vault://secret/infra/tailscale"
	}
	var vault secrets.VaultResolver
	id, err := vault.Resolve(ptr + "#client_id")
	if err != nil {
		return "", err
	}
	secret, err := vault.Resolve(ptr + "#client_secret")
	if err != nil {
		return "", err
	}
	m := tskey.Minter{ClientID: id, ClientSecret: secret}
	return m.AuthKey(context.Background(), tags, "houseparty "+host)
}

func ensureAuthKey(a *provisionArgs) error {
	if a.proxmox.SkipBootstrap {
		return nil
	}
	key := a.authKey
	if key == "" {
		var err error
		key, err = mintAuthKey(a.tags, a.host)
		if err != nil {
			return fmt.Errorf("provisioning needs a Tailscale auth key: pass --ts-authkey or set TS_AUTHKEY (minting one failed: %w)", err)
		}
	}
	bootstrap, err := a.renderWithKey(key)
	if err != nil {
		return err
	}
	a.bootstrap = bootstrap
	return nil
}

func doProvision(ctx *Context, provName string, a provisionArgs) error {
	def, canProvision := providers.ProvisionDefaults(provName)
	if !canProvision {
		return fmt.Errorf("provider %q cannot provision (supported: hetzner, vultr, proxmox)", provName)
	}
	// A dry run describes the box without touching the API, so it must not
	// require a token the operator only needs for the real thing.
	if ctx.DryRun {
		if provName == "proxmox" {
			step := "run the bootstrap over SSH as " + orVal(a.proxmox.SSHUser, "root")
			if a.proxmox.SkipBootstrap {
				step = "leave the guest ready for manual bootstrap"
			}
			fmt.Fprintf(ctx.Out, "would clone proxmox template %s into %q (size=%s node=%s) and %s\n",
				orVal(orVal(a.proxmox.Template, os.Getenv("HOUSEPARTY_PVE_TEMPLATE")), "<--template>"),
				a.host, orVal(a.serverType, def.ServerType),
				orVal(a.location, os.Getenv("PVE_NODE")), step)

		} else {
			fmt.Fprintf(ctx.Out, "would create %s box %q (type=%s location=%s image=%s) with cloud-init bootstrap\n",
				provName, a.host, orVal(a.serverType, def.ServerType), orVal(a.location, def.Location), orVal(a.image, def.Image))
		}
		if a.declare != nil {
			data, err := a.declare("<" + provName + " id>")
			if err != nil {
				return err
			}
			fmt.Fprintf(ctx.Out, "would write %s:\n%s", relPath(a.registryPath, a.manifestPath), data)
		}
		return nil
	}

	prov, err := findProvisioner(provName)
	if err != nil {
		return err
	}
	// Checked after the dry run and the provider, for the same reason the
	// provider token is: a key is only needed to build a box, and a minted key
	// is wasted on a run that cannot build one.
	if err := ensureAuthKey(&a); err != nil {
		return err
	}

	fmt.Fprintf(ctx.Err, "%s\n", ui.Info(fmt.Sprintf("creating %s box %q…", provName, a.host)))
	opts := providers.ProvisionOpts{
		Name:       a.host,
		ServerType: a.serverType,
		Location:   a.location,
		Image:      a.image,
		UserData:   a.bootstrap,
		SSHKeyIDs:  a.sshKeys,
	}

	var res *providers.Provisioned
	if px, ok := prov.(*providers.Proxmox); ok {
		// Proxmox clones, boots, waits for the guest agent and then runs the
		// bootstrap over SSH — minutes of work in several distinct stages, so it
		// reports each one rather than going quiet and looking hung.
		po := a.proxmox
		po.Progress = func(line string) { fmt.Fprintln(ctx.Err, ui.Dim("  "+line)) }
		res, err = px.ProvisionOn(opts, po)
	} else {
		res, err = prov.Provision(opts)
	}
	if a.declare != nil && res != nil {
		// Declared even when a later stage failed: the guest exists and is
		// left in place, so the registry must say so.
		if derr := recordMachine(ctx, a, provName, res.ID); derr != nil {
			return errors.Join(err, derr)
		}
	}
	if err != nil {
		return err
	}
	fmt.Fprintln(ctx.Out, ui.OK(fmt.Sprintf("created %s server id=%s ip=%s", res.Provider, res.ID, orDash(res.IPv4))))

	// Without a machine to declare, record the provider id on the primary
	// service so reconcile can track it.
	if a.declare == nil {
		if e, _, err := loadOrNewEnv(a.manifestPath, a.project, a.env); err == nil {
			if s := e.Primary(); s != nil {
				s.ProviderID = res.ID
				s.Provider = provName
				_ = writeEnv(a.manifestPath, e)
			}
		}
	}
	if a.proxmox.SkipBootstrap {
		return nil
	}
	fmt.Fprintln(ctx.Out)
	fmt.Fprintln(ctx.Out, ui.Dim("the box is booting and joining your tailnet; give it a minute, then:"))
	fmt.Fprintf(ctx.Out, "  houseparty status %s %s\n", a.project, a.env)
	fmt.Fprintf(ctx.Out, "  houseparty join %s %s\n", a.project, a.env)
	return nil
}

// providerVaultKeys is where provisioning finds a provider key that is not
// in the environment. Only init reads it: providers.Detected never does, so
// status and cost never touch Vault.
var providerVaultKeys = map[string]string{
	"vultr":   "vault://secret/infra/vultr#api_key",
	"hetzner": "vault://secret/infra/hetzner#api_key",
}

// findProvisioner returns the provider to build a box on: one detected from
// the environment, else one keyed from Vault. A provider read through the
// Clawband gateway cannot provision, and Detected skips the variable for it,
// so the variable is read here as well.
func findProvisioner(provName string) (providers.Provisioner, error) {
	active, _ := providers.Detected()
	for _, p := range active {
		if p.Name() == provName {
			if pr, ok := p.(providers.Provisioner); ok {
				return pr, nil
			}
		}
	}
	ptr, ok := providerVaultKeys[provName]
	if !ok {
		return nil, fmt.Errorf("provider %q has no credentials in the environment (set %s)", provName, tokenEnvFor(provName))
	}
	key := os.Getenv(tokenEnvFor(provName))
	if key == "" {
		var err error
		if key, err = (secrets.VaultResolver{}).Resolve(ptr); err != nil {
			return nil, fmt.Errorf("provider %q has no credentials: set %s, or fix Vault: %w", provName, tokenEnvFor(provName), err)
		}
	}
	if provName == "hetzner" {
		return &providers.Hetzner{Token: key}, nil
	}
	return &providers.Vultr{Token: key}, nil
}

// recordMachine writes the manifest with the new box declared under its id,
// then checks the whole registry, which is where a provider id declared twice
// shows up.
func recordMachine(ctx *Context, a provisionArgs, provName, id string) error {
	data, err := a.declare(id)
	if err != nil {
		return fmt.Errorf("box %s was created but not declared: %w", id, err)
	}
	if err := writeManifest(a.manifestPath, data); err != nil {
		return fmt.Errorf("box %s was created but not declared: %w", id, err)
	}
	fmt.Fprintln(ctx.Out, ui.OK(fmt.Sprintf("declared machine %s (%s %s) in %s",
		a.host, provName, id, relPath(a.registryPath, a.manifestPath))))
	if _, err := registry.Load(a.registryPath); err != nil {
		fmt.Fprintln(ctx.Err, ui.Warn("the registry does not validate after the write: "+err.Error()))
	}
	return nil
}

func printInitNextSteps(ctx *Context, project, env, host, scriptPath, composePath, backupPath, primary string, tags []string) {
	w := ctx.Out
	fmt.Fprintln(w)
	fmt.Fprintln(w, ui.Bold("Next steps"))
	if composePath != "" {
		fmt.Fprintf(w, "  1. Review what the box will run: %s\n", composePath)
		fmt.Fprintf(w, "     …and how it gets there: %s\n", scriptPath)
	} else {
		fmt.Fprintf(w, "  1. Review the bootstrap: %s\n", scriptPath)
	}
	fmt.Fprintf(w, "  2. Provision automatically:  houseparty init %s %s --provision hetzner\n", project, env)
	fmt.Fprintf(w, "     (or --provision vultr, or --provision proxmox --template <name> for the local\n")
	fmt.Fprintln(w, "     hypervisor). For manual setup, set TS_AUTHKEY on the target before running the bootstrap.")
	fmt.Fprintf(w, "  3. Ensure your ACL owns these tags: %s\n", strings.Join(tags, ", "))
	fmt.Fprintf(w, "     houseparty tags %s %s\n", project, env)
	if backupPath != "" {
		fmt.Fprintf(w, "  The bootstrap installs daily on-box Postgres backups. On a box that predates them:\n")
		fmt.Fprintf(w, "     houseparty run %s %s %s -- sudo bash -s < %s\n", project, env, primary, backupPath)
	}
}

// hostSuffix names the box after what the stack makes it. A stack whose only
// service is a machine builds a box you work on rather than one that serves, and
// defaulting it to "<project>-<env>-web" would put a name in the registry that
// describes the wrong thing — and one that would not match the box already
// registered under "-machine".
func hostSuffix(st *stack.Stack) string {
	if len(st.Services) == 1 && st.Services[0].Role == registry.RoleMachine {
		return "machine"
	}
	return "web"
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
	case "proxmox":
		return "PVE_URL, PVE_TOKEN_ID and PVE_NODE (plus PVE_TOKEN_SECRET or a keychain item)"
	default:
		return "the provider's token env var"
	}
}
