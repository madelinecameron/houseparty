// Package reconcile diffs the declarative registry (intent) against live
// reality (Tailscale nodes + provider inventory) and reports drift. The
// registry always wins as the source of truth; reconcile never mutates
// anything — it only tells you where the world disagrees with the manifests.
package reconcile

import (
	"fmt"
	"sort"
	"strings"

	"github.com/madelinecameron/houseparty/internal/providers"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/workplace-protocols/tailnet"
)

// Severity ranks a finding.
type Severity int

const (
	SevOK Severity = iota
	SevInfo
	SevWarn
	SevError
)

func (s Severity) String() string {
	switch s {
	case SevOK:
		return "ok"
	case SevInfo:
		return "info"
	case SevWarn:
		return "warn"
	default:
		return "error"
	}
}

// MarshalJSON renders severity as its label rather than an opaque integer.
func (s Severity) MarshalJSON() ([]byte, error) {
	return []byte(`"` + s.String() + `"`), nil
}

// Finding is a single reconciled observation.
type Finding struct {
	Severity Severity `json:"severity"`
	Ref      string   `json:"ref"` // service/env ref or resource name it concerns
	Message  string   `json:"message"`
}

// Report is the full set of findings plus what could not be checked.
type Report struct {
	Findings   []Finding `json:"findings"`
	Unchecked  []string  `json:"unchecked"`   // e.g. "tailscale (not installed)", "vultr (set VULTR_API_KEY)"
	SourcesRun []string  `json:"sources_run"` // which live sources were actually consulted
}

// Inputs bundles the live state to reconcile against. Any field may be nil,
// in which case the corresponding checks are skipped and noted as unchecked.
type Inputs struct {
	Status    *tailnet.Status
	Resources []providers.Resource
	// ProvidersSkipped are provider names whose creds were absent.
	ProvidersSkipped []string
	// ProvidersChecked names the providers whose inventory is present in
	// Resources. Empty means "assume everything in Resources is complete",
	// which keeps older callers and tests behaving as before.
	ProvidersChecked []string
	TailscaleSkipped string // non-empty reason if tailscale was not consulted
}

// checked reports whether a provider's inventory was actually gathered, and so
// whether a missing resource means the resource is gone rather than unlooked-for.
func (in Inputs) checked(provider string) bool {
	if len(in.ProvidersChecked) == 0 {
		return true
	}
	for _, p := range in.ProvidersChecked {
		if p == provider {
			return true
		}
	}
	return false
}

func (r *Report) add(sev Severity, ref, msg string) {
	r.Findings = append(r.Findings, Finding{Severity: sev, Ref: ref, Message: msg})
}

// Max returns the highest severity in the report (SevOK if empty).
func (r *Report) Max() Severity {
	m := SevOK
	for _, f := range r.Findings {
		if f.Severity > m {
			m = f.Severity
		}
	}
	return m
}

// Run reconciles scope against live inputs. Pass a single env for
// `status <project> <env>`, or every env for a full sweep.
//
// claims is what the *whole* registry accounts for, which is not the same as
// scope: reconciling one env still sweeps every live node and resource, and
// another project's database is that project's, not untracked. Passing the
// scope here instead would report the rest of the fleet as drift. Nil means
// "nothing is claimed", so callers narrowing the scope must build it from the
// full registry — see registry.Own.
func Run(scope []*registry.Env, claims *registry.Ownership, in Inputs) *Report {
	rep := &Report{}
	if in.Status != nil {
		rep.SourcesRun = append(rep.SourcesRun, "tailscale")
	} else if in.TailscaleSkipped != "" {
		rep.Unchecked = append(rep.Unchecked, "tailscale ("+in.TailscaleSkipped+")")
	}
	if in.Resources != nil || len(in.ProvidersSkipped) == 0 {
		rep.SourcesRun = append(rep.SourcesRun, "providers")
	}
	for _, s := range in.ProvidersSkipped {
		rep.Unchecked = append(rep.Unchecked, s)
	}

	if claims == nil {
		claims = registry.Own(nil)
	}

	for _, env := range scope {
		for _, svc := range env.Services {
			ref := registry.Ref{Project: env.Project, Env: env.Env, Service: svc.Name}.String()
			reconcileService(rep, env, svc, ref, in)
		}
	}

	// Untracked reality: things that exist but no manifest references.
	if in.Status != nil {
		for _, n := range in.Status.Nodes {
			if n.Host == "" {
				continue
			}
			if _, claimed := claims.Host(n.Host); claimed {
				continue
			}
			// Only flag nodes that look like project infra (carry a tag), to
			// avoid nagging about laptops and phones.
			if len(n.Tags) > 0 {
				rep.add(SevInfo, n.Host, fmt.Sprintf("tailnet node %q (tags %s) is not in any manifest", n.Host, strings.Join(n.Tags, ",")))
			}
		}
	}
	for _, res := range in.Resources {
		if _, claimed := claims.Resource(res.Provider, res.ID); claimed {
			continue
		}
		// A cluster reported as one resource is N machines, and an unclaimed
		// one costs N times what its line suggests. Saying so here is the
		// difference between "adopt this sometime" and "this is the biggest
		// thing you are not tracking".
		desc := res.Kind
		if res.Units > 1 {
			desc = fmt.Sprintf("%s, %d nodes", res.Kind, res.Units)
		}
		rep.add(SevInfo, res.Name, fmt.Sprintf("%s resource %q (%s) is not in any manifest", res.Provider, res.Name, desc))
	}

	sort.SliceStable(rep.Findings, func(i, j int) bool {
		if rep.Findings[i].Severity != rep.Findings[j].Severity {
			return rep.Findings[i].Severity > rep.Findings[j].Severity
		}
		return rep.Findings[i].Ref < rep.Findings[j].Ref
	})
	return rep
}

func reconcileService(rep *Report, env *registry.Env, svc *registry.Service, ref string, in Inputs) {
	// Tailscale checks for host-bound services.
	if in.Status != nil && svc.Host != "" && needsTailnet(svc) {
		node := in.Status.Lookup(svc.Host)
		switch {
		case node == nil:
			rep.add(SevError, ref, fmt.Sprintf("host %q not found in tailnet", svc.Host))
		case !node.Online:
			rep.add(SevWarn, ref, fmt.Sprintf("host %q is offline (last seen %s)", svc.Host, node.LastSeen.Format("2006-01-02 15:04")))
		default:
			rep.add(SevOK, ref, fmt.Sprintf("host %q online at %s", svc.Host, strings.Join(node.Addrs, ",")))
			checkTags(rep, ref, svc, node)
		}
	}

	// Provider checks for services with a known provider id — but only for
	// providers whose inventory was actually gathered. Absence is only evidence
	// of deletion if we looked: with one provider configured and another not,
	// every service on the unchecked provider would otherwise be reported as
	// deleted, which is both alarming and wrong.
	if in.Resources != nil && svc.ProviderID != "" && in.checked(svc.Provider) {
		var found *providers.Resource
		for i := range in.Resources {
			if in.Resources[i].Provider == svc.Provider && in.Resources[i].ID == svc.ProviderID {
				found = &in.Resources[i]
				break
			}
		}
		if found == nil {
			rep.add(SevError, ref, fmt.Sprintf("%s resource %s (id %s) declared in manifest no longer exists", svc.Provider, svc.Name, svc.ProviderID))
		} else if isDown(found.Status) {
			rep.add(SevWarn, ref, fmt.Sprintf("%s resource %q is %s", svc.Provider, found.Name, found.Status))
		}
	}
}

func checkTags(rep *Report, ref string, svc *registry.Service, node *tailnet.Node) {
	if len(svc.Tags) == 0 {
		return
	}
	have := map[string]bool{}
	for _, t := range node.Tags {
		have[t] = true
	}
	var missing []string
	for _, want := range svc.Tags {
		if !have[want] {
			missing = append(missing, want)
		}
	}
	if len(missing) > 0 {
		rep.add(SevWarn, ref, fmt.Sprintf("node %q is missing tags %s (run `houseparty tags`)", svc.Host, strings.Join(missing, ",")))
	}
}

// needsTailnet reports whether a service's host should be a tailnet member.
func needsTailnet(svc *registry.Service) bool {
	switch svc.Connect {
	case registry.ConnectTailscaleSSH:
		return true
	case registry.ConnectSSH:
		// Plain ssh may target a tailnet host by MagicDNS name, but we can't be
		// sure; only check if the host has no dots (looks like a short name).
		return !strings.Contains(svc.Host, ".")
	default:
		return false
	}
}

func isDown(status string) bool {
	switch strings.ToLower(status) {
	case "running", "active", "available", "ok", "online", "":
		return false
	default:
		return true
	}
}
