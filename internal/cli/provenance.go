package cli

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/madelinecameron/houseparty/internal/connect"

	"github.com/madelinecameron/houseparty/internal/provenance"
	"github.com/madelinecameron/houseparty/internal/providers"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/ui"
)

var cmdProvenance = &Command{
	Name:  "provenance",
	Args:  "[project] [env] [service]",
	Short: "Compare the revision running in prod against the repo's latest commit",
	Long: `Read the revision a service is actually running and compare it to the tip of
its source branch: in-sync, or drifted. Services declare where their code comes
from and how to read the running revision via a 'source' block:

  source:
    repo: git@github.com:example-org/acme.git
    branch: main
    revision_from: image-label  # image-label | render-api | file

The running revision is read over the service's own connect method (image-label
inspects the running container, file reads a REVISION file, both on the box;
render-api queries Render); the repo tip comes from 'git ls-remote'. A compose
service with a repo and a deploy.service needs no revision_from: its
container's image revision label is read, or its tag when the tag is a commit. Use
--dry-run to print how each revision would be read without touching anything.

  houseparty provenance                 # every service in the registry
  houseparty provenance acme prod
  houseparty provenance acme prod web
  houseparty provenance acme prod --dry-run
  houseparty provenance --json`,
	Run: runProvenance,
}

func runProvenance(ctx *Context, args []string) error {
	// Honor --dry-run/--json whether they lead the whole command line (parsed as
	// global flags) or trail the subcommand args, so the help examples are
	// accurate regardless of placement.
	if popFlag(&args, "--dry-run") {
		ctx.DryRun = true
	}
	if popFlag(&args, "--json") {
		ctx.JSON = true
	}

	reg, err := ctx.Registry()
	if err != nil {
		return err
	}

	// With no project/env this reports the whole registry, which lets a caller
	// (e.g. Operations) read every service's provenance in one shot.
	envs, only, err := selectEnvs(reg, args)
	if err != nil {
		return err
	}

	var results []provenance.Result
	for _, env := range envs {
		for _, svc := range env.Services {
			if only != "" && svc.Name != only {
				continue
			}
			results = append(results, ctx.provenanceOf(env, svc))
		}
	}

	if ctx.JSON {
		return ctx.writeJSON(results)
	}
	printProvenance(ctx, results)
	return nil
}

// provenanceOf resolves one service's provenance, honoring --dry-run (which
// reports how each revision would be read without executing).
func (ctx *Context) provenanceOf(env *registry.Env, svc *registry.Service) provenance.Result {
	ref := registry.Ref{Project: env.Project, Env: env.Env, Service: svc.Name}.String()
	res := provenance.Result{Ref: ref, Drift: provenance.DriftNoSource}
	if svc.Source != nil {
		res.Repo = svc.Source.Repo
		res.Branch = provenance.Branch(svc.Source)
	}

	read, err := provenance.PlanRead(svc)
	if err != nil {
		res.Drift = provenance.DriftUnknown
		res.Note = err.Error()
		return res
	}
	if read == nil {
		return res // no-source
	}
	res.Method = read.Method

	if ctx.DryRun {
		res.Drift = provenance.DriftUnknown
		res.Note = ctx.readNote(svc, read)
		return res
	}

	deployed, err := ctx.readDeployed(svc, read)
	if err != nil {
		res.Drift = provenance.DriftUnknown
		res.Note = "read deployed revision: " + err.Error()
		return res
	}
	if pin := svc.Source.Revision; pin != "" {
		res.Deployed = provenance.Short(deployed)
		res.Pinned = provenance.Short(pin)
		res.Drift = provenance.Classify(deployed, pin)
		return res
	}
	tip, err := readRepoTip(res.Repo, res.Branch)
	if err != nil {
		res.Deployed = provenance.Short(deployed)
		res.Drift = provenance.DriftUnknown
		res.Note = "read repo tip: " + err.Error()
		return res
	}

	res.Deployed = provenance.Short(deployed)
	res.RepoTip = provenance.Short(tip)
	res.Drift = provenance.Classify(deployed, tip)
	return res
}

// readDeployed runs the planned read and returns the deployed SHA.
func (ctx *Context) readDeployed(svc *registry.Service, read *provenance.Read) (string, error) {
	if read.Method == registry.RevisionFromRenderAPI {
		token := os.Getenv(ctx.Cfg.Providers.RenderTokenEnv)
		if token == "" {
			return "", fmt.Errorf("set %s to read Render deploys", ctx.Cfg.Providers.RenderTokenEnv)
		}
		return providers.Render{Token: token}.DeployCommit(read.RenderID)
	}

	plan, err := connect.Build(svc, connect.Options{
		DefaultUser: ctx.Cfg.DefaultSSHUser,
		Tailnet:     ctx.Cfg.Tailnet,
		Command:     read.RemoteCmd,
	})
	if err != nil {
		return "", err
	}
	out, err := output(plan.Argv)
	if err != nil {
		return "", err
	}
	return read.Parse(out), nil
}

// readRepoTip asks the remote for a branch's tip SHA without cloning.
func readRepoTip(repo, branch string) (string, error) {
	if repo == "" {
		return "", fmt.Errorf("service declares no source.repo")
	}
	out, err := output([]string{"git", "ls-remote", repo, "refs/heads/" + branch})
	if err != nil {
		return "", err
	}
	tip := provenance.ParseLsRemote(out)
	if tip == "" {
		return "", fmt.Errorf("branch %q not found on %s", branch, repo)
	}
	return tip, nil
}

// readNote renders how a revision would be read, for --dry-run.
func (ctx *Context) readNote(svc *registry.Service, read *provenance.Read) string {
	if read.Method == registry.RevisionFromRenderAPI {
		return read.Note
	}
	plan, err := connect.Build(svc, connect.Options{
		DefaultUser: ctx.Cfg.DefaultSSHUser,
		Tailnet:     ctx.Cfg.Tailnet,
		Command:     read.RemoteCmd,
	})
	if err != nil {
		return read.Note + " (" + err.Error() + ")"
	}
	return plan.String()
}

// output runs a command and returns trimmed stdout, folding stderr into the
// error so a failed read explains itself.
func output(argv []string) (string, error) {
	cmd := exec.Command(argv[0], argv[1:]...)
	var stderr strings.Builder
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return "", fmt.Errorf("%w: %s", err, msg)
		}
		return "", err
	}
	return string(out), nil
}

func printProvenance(ctx *Context, results []provenance.Result) {
	w := ctx.Out
	if len(results) == 0 {
		fmt.Fprintln(w, ui.Dim("no services in scope"))
		return
	}
	t := ui.NewTable("SERVICE", "DEPLOYED", "REPO TIP", "STATUS")
	for _, r := range results {
		want := dashIfEmpty(r.RepoTip)
		if r.Pinned != "" {
			want = r.Pinned + " (pinned)"
		}
		t.Row(r.Ref, dashIfEmpty(r.Deployed), want, driftLabel(r.Drift))
	}
	t.Render(w)

	for _, r := range results {
		if r.Note != "" {
			fmt.Fprintf(w, "%s  %s\n", ui.Dim(r.Ref), ui.Dim(r.Note))
		}
	}
}

func driftLabel(d provenance.Drift) string {
	switch d {
	case provenance.DriftInSync:
		return ui.Green("in-sync")
	case provenance.DriftDrifted:
		return ui.Yellow("drifted")
	case provenance.DriftNoSource:
		return ui.Dim("no source")
	default:
		return ui.Dim("unknown")
	}
}

func dashIfEmpty(s string) string {
	if s == "" {
		return ui.Dim("—")
	}
	return s
}
