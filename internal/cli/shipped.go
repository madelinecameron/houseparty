package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/notify"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/ui"
	"github.com/madelinecameron/workplace-protocols/repoid"
)

// shipTimeout bounds one SHIPPED send, so a slow Mailbox never holds a deploy.
const shipTimeout = 10 * time.Second

// Shipped is the body of a SHIPPED message.
type Shipped struct {
	RepoID      string `json:"repo_id"`
	Environment string `json:"environment"`
	HeadSHA     string `json:"head_sha,omitempty"`
	Service     string `json:"service,omitempty"`
}

// sendShipped sends SHIPPED through the configured notifier. It names no
// recipient: on Mailbox, the type's routes decide who reads it.
func (c *Context) sendShipped(m Shipped) error {
	n, err := c.notifier()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), shipTimeout)
	defer cancel()
	_, err = n.Send(ctx, notify.Message{Type: "SHIPPED", Body: m})
	return err
}

// announceShipped sends SHIPPED for a successful prod deploy. Any failure is
// a warning, since the deploy already happened, except when Mailbox routes
// SHIPPED nowhere: nobody reads it then, so there is nothing to warn about.
func announceShipped(ctx *Context, svc *registry.Service, r history.Record) {
	if ctx.SendShipped == nil || !r.OK || r.Env != "prod" {
		return
	}
	if r.Repo == "" {
		fmt.Fprintln(ctx.Err, ui.Warn(fmt.Sprintf("not sending SHIPPED: %s declares no source repo", svc.Name)))
		return
	}
	m := Shipped{
		RepoID:      repoid.RepoID(r.Repo, ""),
		Environment: "prod",
		Service:     registry.Ref{Project: r.Project, Env: r.Env, Service: r.Service}.String(),
		HeadSHA:     r.Revision,
	}
	if err := ctx.SendShipped(m); err != nil {
		if strings.Contains(err.Error(), "SHIPPED has no routes") {
			return
		}
		reason, _, _ := strings.Cut(strings.TrimSpace(err.Error()), "\n")
		fmt.Fprintln(ctx.Err, ui.Warn("could not send SHIPPED: "+reason))
	}
}
