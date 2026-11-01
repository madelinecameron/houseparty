package cli

import (
	"context"
	"fmt"
	"strings"
	"time"

	"example.invalid/legacy/mailbox/client"
	"github.com/madelinecameron/houseparty/internal/history"
	"github.com/madelinecameron/houseparty/internal/mailclient"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/ui"
	"github.com/madelinecameron/workplace-protocols/repoid"
)

// shipTimeout bounds one SHIPPED send, so a slow Mailbox never holds a deploy.
const shipTimeout = 10 * time.Second

// sendShipped sends SHIPPED through Mailbox from MAILBOX_TOKEN's identity. It
// names no recipient: the type's route decides who
// reads it.
func sendShipped(m client.Shipped) error {
	mc, err := mailclient.FromEnv()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), shipTimeout)
	defer cancel()
	_, err = mc.Send(ctx, m)
	return err
}

// announceShipped sends SHIPPED for a successful prod deploy. Any failure is
// a warning: the deploy already happened.
func announceShipped(ctx *Context, svc *registry.Service, r history.Record) {
	if ctx.SendShipped == nil || !r.OK || r.Env != "prod" {
		return
	}
	if r.Repo == "" {
		fmt.Fprintln(ctx.Err, ui.Warn(fmt.Sprintf("not sending SHIPPED: %s declares no source repo", svc.Name)))
		return
	}
	m := client.Shipped{
		RepoID:      repoid.RepoID(r.Repo, ""),
		Environment: client.ShippedEnvironmentProd,
		Service:     registry.Ref{Project: r.Project, Env: r.Env, Service: r.Service}.String(),
		HeadSHA:     r.Revision,
	}
	if err := ctx.SendShipped(m); err != nil {
		reason, _, _ := strings.Cut(strings.TrimSpace(err.Error()), "\n")
		fmt.Fprintln(ctx.Err, ui.Warn("could not send SHIPPED: "+reason))
	}
}
