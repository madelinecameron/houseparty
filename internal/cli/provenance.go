package cli

import (
	"fmt"
	"os"
	"os/exec"
	"strings"

	"houseparty/internal/connect"
	"houseparty/internal/provenance"
	"houseparty/internal/providers"
	"houseparty/internal/registry"
	"houseparty/internal/ui"
)

var cmdProvenance = &Command{
	Name:  "provenance",
	Args:  "<project> <env> [service]",
	Short: "Compare the revision running in prod against the repo's latest commit",
	Long: `Read the revision a service is actually running and compare it to the tip of
its source branch: in-sync, or drifted. Services declare where their code comes
from and how to read the running revision via a 'source' block:

  source:
    repo: git@github.com:example-org/acme.git
    branch: main
    revision_from: kamal        # kamal | render-api | file | image-label

The running revision is read over the service's own connect method (kamal/file/
image-label read the box; render-api queries Render); the repo tip comes from
'git ls-remote'. Use --dry-run to print how each revision would be read without
touching anything.

  houseparty provenance acme prod
  houseparty provenance acme prod web
  houseparty provenance acme prod --dry-run
  houseparty provenance acme prod --json

Tier 1: in-sync vs drifted plus both SHAs. Exact ahead/behind and at-risk
uncommitted work arrive with the poppy bridge (Tier 2).`,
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

	var envs []*registry.Env
	var only string // limit to one service when given
	switch {
	case len(args) >= 3:
		m, err := reg.Resolve(args[0], args[1], args[2])
		if err != nil {
			return err
		}
		envs = []*registry.Env{m.Env}
		only = m.Service.Name
	case len(args) == 2:
		m, err := reg.Resolve(args[0], args[1], "")
		if err != nil {
			return err
		}
		envs = []*registry.Env{m.Env}
	default:
		return fmt.Errorf("need <project> <env> [service]")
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
	return provenance.ParseRevision(out), nil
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
			return "", fmt.Errorf("%s: %s", err, msg)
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
		t.Row(r.Ref, dashIfEmpty(r.Deployed), dashIfEmpty(r.RepoTip), driftLabel(r.Drift))
	}
	t.Render(w)

	// Notes (errors, dry-run read plans, no-source) printed below the table.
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
