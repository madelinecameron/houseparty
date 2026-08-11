// Package providers reads live inventory from the hosting providers houseparty
// spans (Hetzner, Vultr, Render). It is strictly read-only here: reconcile uses
// it to detect drift between the registry and what actually exists. Credentials
// come from environment variables; a provider with no token is simply skipped.
package providers

import (
	"fmt"
	"os"
	"sort"
)

// Resource is a provider-agnostic view of one live thing (a VPS or a managed
// service) used for drift detection and cost estimation.
type Resource struct {
	Provider string // hetzner|vultr|render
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
		env     string
		account string // Clawband integration account, per provider
		mk      func(string) Provider
	}{
		{"HETZNER_TOKEN", "CLAWBAND_HETZNER_ACCOUNT", func(t string) Provider { return &Hetzner{Token: t} }},
		{"VULTR_API_KEY", "CLAWBAND_VULTR_ACCOUNT", func(t string) Provider { return &Vultr{Token: t} }},
		{"RENDER_API_KEY", "CLAWBAND_RENDER_ACCOUNT", func(t string) Provider { return &Render{Token: t} }},
	}

	cbToken := os.Getenv("CLAWBAND_TOKEN")
	cbURL := os.Getenv("CLAWBAND_URL")

	for _, c := range candidates {
		name := c.mk("").Name()

		// Prefer the gateway when it is configured for this provider: it means
		// houseparty holds no credential for it at all. A direct token stays
		// usable as a fallback, so a gateway outage degrades rather than blinds.
		if account := os.Getenv(c.account); cbToken != "" && account != "" {
			if cbURL == "" {
				skipped = append(skipped, fmt.Sprintf("%s (set CLAWBAND_URL)", name))
				continue
			}
			active = append(active, &Clawband{
				BaseURL: cbURL, Token: cbToken, Provider: name, AccountID: account,
			})
			continue
		}

		if tok := os.Getenv(c.env); tok != "" {
			active = append(active, c.mk(tok))
			continue
		}

		if cbToken != "" {
			skipped = append(skipped, fmt.Sprintf("%s (set %s or %s)", name, c.env, c.account))
		} else {
			skipped = append(skipped, fmt.Sprintf("%s (set %s)", name, c.env))
		}
	}
	return active, skipped
}

// GatherAll lists resources from every active provider, collecting per-provider
// errors rather than failing the whole sweep.
func GatherAll(provs []Provider) (resources []Resource, errs []error) {
	for _, p := range provs {
		rs, err := p.List()
		if err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", p.Name(), err))
			continue
		}
		resources = append(resources, rs...)
	}
	sort.Slice(resources, func(i, j int) bool {
		if resources[i].Provider != resources[j].Provider {
			return resources[i].Provider < resources[j].Provider
		}
		return resources[i].Name < resources[j].Name
	})
	return resources, errs
}
