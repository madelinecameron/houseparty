package cli

import (
	"context"
	"fmt"
	"strings"

	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/leadtime"
	"github.com/madelinecameron/houseparty/internal/notify"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/ui"
	"github.com/madelinecameron/workplace-protocols/repoid"
)

// DeployResultType is the message type deploy --notify sends.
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

// sendDeployResult sends m to address through the configured notifier.
func (c *Context) sendDeployResult(address string, m DeployResult) (string, error) {
	n, err := c.notifier()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(context.Background(), shipTimeout)
	defer cancel()
	return n.Send(ctx, notify.Message{Type: DeployResultType, To: []string{address}, Body: m})
}

// newDeployResult fills the message for one service from its deploy record.
func newDeployResult(r history.Record, result, reason, rolledBackTo string, excerpt []string) DeployResult {
	m := DeployResult{
		Result:        result,
		Reason:        reason,
		Service:       registry.Ref{Project: r.Project, Env: r.Env, Service: r.Service}.String(),
		Environment:   r.Env,
		Revision:      r.Revision,
		RolledBackTo:  rolledBackTo,
		HealthExcerpt: healthExcerpt(excerpt),
		HistoryID:     r.ID,
		PRURL:         r.PRURL,
		WorkRef:       r.WorkRef,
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
		messageID, err := ctx.SendDeployResult(a, m)
		if err != nil {
			reason, _, _ := strings.Cut(strings.TrimSpace(err.Error()), "\n")
			fmt.Fprintln(ctx.Err, ui.Warn(fmt.Sprintf("could not send %s to %s: %s", DeployResultType, a, reason)))
			continue
		}
		line := fmt.Sprintf("sent %s (%s) for %s to %s", DeployResultType, m.Result, m.Service, a)
		if messageID != "" {
			line += " message_id=" + messageID
		}
		fmt.Fprintln(ctx.Err, ui.Info(line))
	}
}
