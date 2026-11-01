package cli

import (
	"context"
	"encoding/json"
	"flag"
	"fmt"
	"time"

	"example.invalid/legacy/mailbox/apiclient"
	"example.invalid/legacy/mailbox/client"
	"github.com/madelinecameron/houseparty/internal/brief"
	"github.com/madelinecameron/houseparty/internal/fleet"
	"github.com/madelinecameron/houseparty/internal/mailclient"
	"github.com/madelinecameron/houseparty/internal/poppybridge"
)

var cmdBrief = &Command{
	Name:  "brief",
	Args:  "",
	Short: "Compose the fleet's state into one report and send it as mail",
	Long: `Collect what the fleet already knows — credentials poppy found where they
should not be, machines behind the contract, machines that have stopped
reporting, uncommitted and unpushed work — and send it as a DIGEST. Mailbox
routes DIGEST to whoever reads it; --to names a recipient instead.

Everything in it is available today by running three commands and reading three
tables. The point is that nobody does that on a Tuesday, and the one thing that
does push notifications says so little that it trained everyone to ignore it.

  houseparty brief --dry-run           # print it, send nothing
  houseparty brief
  houseparty brief --to human:operator
  houseparty brief --json

Sending needs MAILBOX_TOKEN, a Mailbox API key, which also names the sender.
MAILBOX_URL defaults to https://mailbox.example.invalid. --dry-run needs
neither.`,
	Run: runBrief,
}

func runBrief(ctx *Context, args []string) error {
	fs := flag.NewFlagSet("brief", flag.ContinueOnError)
	fs.SetOutput(ctx.Err)
	// --dry-run and --json are global flags the root parser already owns and
	// exposes on Context. Redefining them here would shadow flags the dispatcher
	// has consumed, so the local set is silently never populated.
	var (
		to    = fs.String("to", "", "recipient address; empty sends by the DIGEST type route")
		since = fs.Duration("since", 24*time.Hour, "period the report covers")
	)
	if err := fs.Parse(args); err != nil {
		return err
	}
	if fs.NArg() > 0 {
		return fmt.Errorf("brief takes no arguments")
	}

	now := time.Now()

	// A missing contract or an unreachable poppy is not an error here.
	// brief.Compose says so in the report rather than sending a cheerful empty
	// one, which would read exactly like a fleet with nothing wrong.
	var report *fleet.Report
	if manifest, err := loadWorkplaceProtocols(ctx.Cfg); err == nil && len(manifest.Toolchain.Tools) > 0 {
		machines, _ := gatherInstalled(ctx)
		report = fleet.Reconcile(manifest.Toolchain, machines, tagLookup(ctx))
	}
	// Deliberately not ctx.loadFleet: that returns nil under --dry-run, which is
	// correct for a command that would otherwise act on what it read. Here
	// --dry-run means "do not send", not "do not look" — a dry run that reports
	// an unreachable fleet would be useless for checking what the report says.
	var fleetState *poppybridge.Fleet
	if poppybridge.Available() {
		if f, err := poppybridge.Load(20 * time.Second); err == nil {
			fleetState = f
		} else {
			fmt.Fprintln(ctx.Err, "poppy unavailable:", err)
		}
	}

	digest := brief.Compose(brief.Input{
		Report: report,
		Fleet:  fleetState,
		Since:  now.Add(-*since),
		Now:    now,
	})

	if ctx.JSON {
		enc := json.NewEncoder(ctx.Out)
		enc.SetIndent("", "  ")
		return enc.Encode(digest)
	}

	if ctx.DryRun {
		printDigest(ctx, digest)
		return nil
	}

	mc, err := mailclient.FromEnv()
	if err != nil {
		return fmt.Errorf("%w, or use --dry-run", err)
	}
	var opts []apiclient.SendOption
	if *to != "" {
		opts = append(opts, apiclient.To(*to))
	}

	cctx, cancel := context.WithTimeout(context.Background(), 45*time.Second)
	defer cancel()

	id, err := mc.Send(cctx, client.Digest{
		Subject:  digest.Subject,
		Period:   digest.Period,
		NeedsYou: digest.NeedsYou,
		Handled:  digest.Handled,
		HeadsUp:  digest.HeadsUp,
		Links:    digest.Links,
	}, opts...)
	if err != nil {
		return err
	}
	if *to == "" {
		fmt.Fprintf(ctx.Out, "sent DIGEST %s by type route\n", id)
	} else {
		fmt.Fprintf(ctx.Out, "sent DIGEST %s to %s\n", id, *to)
	}
	return nil
}

// printDigest renders the report the way a person reads it: the line that
// decides whether to keep reading, then only the sections that have anything in
// them. An empty heading is noise pretending to be structure.
func printDigest(ctx *Context, d brief.Digest) {
	fmt.Fprintln(ctx.Out, d.Subject)
	if d.Period != "" {
		fmt.Fprintf(ctx.Out, "%s\n", d.Period)
	}
	for _, section := range []struct {
		heading string
		items   []string
	}{
		{"Needs you", d.NeedsYou},
		{"Handled", d.Handled},
		{"Heads up", d.HeadsUp},
	} {
		if len(section.items) == 0 {
			continue
		}
		fmt.Fprintf(ctx.Out, "\n%s\n", section.heading)
		for _, item := range section.items {
			fmt.Fprintf(ctx.Out, "  - %s\n", item)
		}
	}
}
