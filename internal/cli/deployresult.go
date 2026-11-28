package cli

import (
	"context"
	"fmt"
	"strings"

	"example.invalid/legacy/mailbox/apiclient"
	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/leadtime"
	"github.com/madelinecameron/houseparty/internal/mailclient"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/ui"
	"github.com/madelinecameron/workplace-protocols/repoid"
)

// DeployResultType is the Mailbox message type deploy --notify sends.
const DeployResultType = "DEPLOY_RESULT"

// maxExcerpt bounds DeployResult.HealthExcerpt.
const maxExcerpt = 1024

// DeployResult tells the session that made a change how its deploy and watch
// went, so it can fix and redeploy.
type DeployResult struct {
	Result        string `json:"result"`
	Reason        string `json:"reason,omitempty"`
	RepoID        string `json:"repo_id,omitempty"`
	Service       string `json:"service"`
	Environment   string `json:"environment"`
	Revision      string `json:"revision,omitempty"`
	RolledBackTo  string `json:"rolled_back_to,omitempty"`
	HealthExcerpt string `json:"health_excerpt,omitempty"`
	HistoryID     string `json:"history_id,omitempty"`
	PRURL         string `json:"pr_url,omitempty"`
	WorkRef       string `json:"work_ref,omitempty"`
}

// sendDeployResult sends m to address from MAILBOX_TOKEN's identity.
func sendDeployResult(address string, m DeployResult) error {
	mc, err := mailclient.FromEnv()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), shipTimeout)
	defer cancel()
	_, err = mc.Send(ctx, apiclient.Raw(DeployResultType, m), apiclient.To(address))
	return err
}

// newDeployResult fills the message for one service from its deploy record.
func newDeployResult(r history.Record, result, reason, rolledBackTo string, excerpt []string, lt *leadtime.Report, workRef string) DeployResult {
	m := DeployResult{
		Result:        result,
		Reason:        reason,
		Service:       registry.Ref{Project: r.Project, Env: r.Env, Service: r.Service}.String(),
		Environment:   r.Env,
		Revision:      r.Revision,
		RolledBackTo:  rolledBackTo,
		HealthExcerpt: healthExcerpt(excerpt),
		HistoryID:     r.ID,
		PRURL:         prURL(r, lt),
		WorkRef:       workRef,
	}
	if r.Repo != "" {
		m.RepoID = repoid.RepoID(r.Repo, "")
	}
	return m
}

// healthExcerpt joins the last failing probe answers, newest last, keeping
// the newest maxExcerpt bytes.
func healthExcerpt(lines []string) string {
	s := strings.Join(lines, "\n")
	if len(s) > maxExcerpt {
		s = s[len(s)-maxExcerpt:]
	}
	return s
}

// prURL is the pull request a deploy shipped, when the leadtime walk found
// exactly one.
func prURL(r history.Record, lt *leadtime.Report) string {
	if lt == nil || len(lt.PRs) != 1 {
		return ""
	}
	repo, ok := leadtime.GitHubRepo(r.Repo)
	if !ok {
		return ""
	}
	return fmt.Sprintf("https://github.com/%s/pull/%d", repo, lt.PRs[0])
}

// notify sends m to every address. A missing token or a failed send is a
// warning: it never changes what the deploy or watch did, or the exit code.
func (ctx *Context) notify(addresses []string, m DeployResult) {
	if ctx.SendDeployResult == nil {
		return
	}
	for _, a := range addresses {
		if err := ctx.SendDeployResult(a, m); err != nil {
			reason, _, _ := strings.Cut(strings.TrimSpace(err.Error()), "\n")
			fmt.Fprintln(ctx.Err, ui.Warn(fmt.Sprintf("could not send %s to %s: %s", DeployResultType, a, reason)))
			continue
		}
		fmt.Fprintln(ctx.Err, ui.Info(fmt.Sprintf("sent %s (%s) for %s to %s", DeployResultType, m.Result, m.Service, a)))
	}
}
