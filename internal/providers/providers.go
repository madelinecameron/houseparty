// Package providers reads live inventory from the hosting providers houseparty
// spans (Hetzner, Vultr, Render, AWS, and the local Proxmox node). Listing is
// strictly read-only: reconcile uses it to detect drift between the registry and
// what actually exists. Credentials come from environment variables; a provider
// with no token is simply skipped.
package providers

import (
	"fmt"
	"os"
	"sort"
)

// Resource is a provider-agnostic view of one live thing (a VPS or a managed
// service) used for drift detection and cost estimation.
type Resource struct {
	Provider string // hetzner|vultr|render|aws|proxmox
	ID       string // provider-native id
	Name     string // provider-native name/label
	Kind     string // server|postgres|redis|web|worker|...
	Status   string // running|suspended|available|...
	Region   string
	IPv4     string

	// Repo and Branch are the connected git source, when the provider exposes it
	// (Render does). Empty for providers/resources with no git link. Lets `import`
	// write a service source so `provenance` can read the deployed revision.
	Repo   string
	Branch string

	// Size is the provider size/plan slug (hetzner "cx22", vultr "vc2-1c-1gb",
	// render "starter"). Used to price a resource from the cost book.
	Size string
	// Units is how many billable units of Size this resource represents. Zero
	// or one means a single machine; a Kubernetes cluster reported as one
	// resource is N nodes of one plan, and is billed as N. Without this a
	// cluster would price as a single node and under-report by a factor of its
	// node count.
	Units int
	// MonthlyUSD is the monthly price the provider stated inline (Hetzner gives
	// this per server type); 0 means unknown, so cost estimation falls back to
	// the embedded price book keyed by Size.
	MonthlyUSD float64
}

func (r Resource) String() string {
	return fmt.Sprintf("%s/%s (%s, %s)", r.Provider, r.Name, r.Kind, r.Status)
}

// Provider lists the live resources for one hosting account.
type Provider interface {
	Name() string
	List() ([]Resource, error)
}

// Detected returns the providers whose credentials are present in the
// environment, along with the names of those that were skipped for lack of a
// token (so the CLI can tell the user what it could not check).
func Detected() (active []Provider, skipped []string) {
	candidates := []struct {
		env string
		mk  func(string) Provider
	}{
		{"HETZNER_TOKEN", func(t string) Provider { return &Hetzner{Token: t} }},
		{"VULTR_API_KEY", func(t string) Provider { return &Vultr{Token: t} }},
		{"RENDER_API_KEY", func(t string) Provider { return &Render{Token: t} }},
	}

	// Ask the gateway what this key may read. Nothing is configured per
	// provider: the grants on the key already say, so being told would only be
	// a chance to disagree with them.
	viaGateway := map[string]bool{}
	cbURL, cbToken := os.Getenv("CLAWBAND_URL"), os.Getenv("CLAWBAND_TOKEN")
	if cbURL != "" && cbToken != "" {
		found, err := DetectClawband(cbURL, cbToken)
		if err != nil {
			// Fall through to direct tokens rather than failing the command:
			// a gateway outage should degrade houseparty, not stop it.
			// The reason is fixed: the gateway's own error can carry its response.
			skipped = append(skipped, "clawband (gateway could not be read)")
		}
		for _, p := range found {
			active = append(active, p)
			viaGateway[p.Name()] = true
		}
	}

	// AWS is not token-in-an-env-var like the others: it goes through the aws
	// CLI, and is opt-in per profile x region.
	awsActive, awsSkipped := awsDetected()
	active = append(active, awsActive...)
	skipped = append(skipped, awsSkipped...)

	// Proxmox is the local hypervisor rather than a rented account, so it takes
	// four settings instead of one token and is never reachable through the
	// gateway. It is skipped like any other unconfigured provider.
	if p, why := proxmoxDetected(); p != nil {
		active = append(active, p)
	} else {
		skipped = append(skipped, why)
	}

	for _, c := range candidates {
		name := c.mk("").Name()
		if viaGateway[name] {
			continue // already read through the gateway, with no local credential
		}
		if tok := os.Getenv(c.env); tok != "" {
			active = append(active, c.mk(tok))
			continue
		}
		if cbToken != "" {
			skipped = append(skipped, fmt.Sprintf("%s (set %s, or grant it on the clawband key)", name, c.env))
		} else {
			skipped = append(skipped, fmt.Sprintf("%s (set %s)", name, c.env))
		}
	}
	return active, skipped
}

// GatherAll lists resources from every active provider, collecting per-provider
// errors rather than failing the whole sweep.
func GatherAll(provs []Provider) (resources []Resource, errs []error) {
	resources, _, errs = Gather(provs)
	return resources, errs
}

// Gather is GatherAll plus the names of the providers that answered.
//
// A provider that errored is deliberately absent from gathered: its inventory
// is unknown, not empty. Treating a failed listing as an empty one reports
// every service on that provider as deleted — one decode error became seven
// phantom deletions before this distinction existed.
func Gather(provs []Provider) (resources []Resource, gathered []string, errs []error) {
	for _, p := range provs {
		rs, err := p.List()
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p.Name(), err))
			continue
		}
		gathered = append(gathered, p.Name())
		resources = append(resources, rs...)
	}
	sort.Slice(resources, func(i, j int) bool {
		if resources[i].Provider != resources[j].Provider {
			return resources[i].Provider < resources[j].Provider
		}
		return resources[i].Name < resources[j].Name
	})
	return resources, gathered, errs
}
