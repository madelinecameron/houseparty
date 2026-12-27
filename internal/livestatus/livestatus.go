// Package livestatus gathers the live state `houseparty status` and the
// houseparty_status MCP tool reconcile against, so both read the same sources
// the same way.
package livestatus

import (
	"context"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/fleettelemetry"
	"github.com/madelinecameron/houseparty/internal/providers"
	"github.com/madelinecameron/houseparty/internal/reconcile"
	"github.com/madelinecameron/workplace-protocols/tailnet"
)

// Now is the clock a gather stamps its readings with.
var Now = time.Now

// Gather reads tailnet, provider inventory, guest identity and fleet
// telemetry, degrading when a source is unavailable. metricsURL is the metrics
// store as metrics.URL resolves it; empty skips telemetry. warn receives one
// fixed line per failed source: a provider's own error can carry a response
// body, so it is never passed on.
func Gather(ctx context.Context, metricsURL string, warn func(string)) reconcile.Inputs {
	in := reconcile.Inputs{Now: Now()}
	in.Telemetry, in.TelemetrySkipped = fleettelemetry.Read(ctx, nil, metricsURL)

	if tailnet.Available() {
		if st, err := tailnet.Fetch(); err != nil {
			in.TailscaleSkipped = "tailscale status could not be read"
		} else {
			in.Status = st
		}
	} else {
		in.TailscaleSkipped = "tailscale CLI not installed"
	}

	active, skipped := providers.Detected()
	in.ProvidersSkipped = skipped
	if len(active) > 0 {
		res, gathered, errs := providers.Gather(active)
		in.Resources = res
		// Only providers that answered count as checked. One that errored has an
		// unknown inventory, not an empty one.
		in.ProvidersChecked = gathered
		report(errs, warn)

		// Identity is a second, deeper read: the inventory above describes the
		// boxes, this asks the machines inside them who they think they are.
		// Only a hypervisor we own can answer, so on a fleet of rented boxes
		// this gathers nothing and the checks that need it stay silent.
		readings, errs := providers.GatherGuests(active)
		for _, r := range readings {
			in.Guests = append(in.Guests, reconcile.Guest{
				Provider: r.Provider, ID: r.ID, Name: r.Name, Hostname: r.Hostname, TailnetAddr: r.TailnetAddr,
			})
		}
		if len(errs) > 0 {
			in.GuestsUnavailable = []string{"proxmox"} // the only provider that reads guests
		}
		report(errs, warn)
	}
	return in
}

// report names each failed source and nothing it said: errors are wrapped as
// "<source>: <detail>".
func report(errs []error, warn func(string)) {
	for _, e := range errs {
		name, _, _ := strings.Cut(e.Error(), ":")
		warn(name + " could not be read")
	}
}

// SourceEnv names the environment variables Gather reads credentials and
// addresses from, so a test can clear them and stay off a configured machine's
// providers.
func SourceEnv() []string {
	return []string{
		"HETZNER_TOKEN", "VULTR_API_KEY", "RENDER_API_KEY", "CLAWBAND_URL", "CLAWBAND_TOKEN",
		"HOUSEPARTY_AWS_PROFILES", "HOUSEPARTY_AWS_REGIONS",
		"PVE_URL", "PVE_TOKEN_ID", "PVE_NODE", "PVE_TOKEN_SECRET", "PVE_KEYCHAIN_SERVICE", "PVE_FINGERPRINT",
		"HOUSEPARTY_METRICS_URL",
	}
}
