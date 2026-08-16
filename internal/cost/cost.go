// Package cost estimates monthly spend by correlating the registry (intent)
// against live provider inventory (reality), and flags orphans — billable
// resources that no manifest references. It is `status` pointed at money: same
// provider_id correlation, valued in dollars.
//
// Estimates come from the price a provider stated inline (Hetzner) or, failing
// that, an embedded price book keyed by the resource's size/plan slug. Anything
// that cannot be priced is reported as unpriced, never counted as zero.
package cost

import (
	_ "embed"
	"fmt"
	"sort"

	"github.com/madelinecameron/houseparty/internal/providers"
	"github.com/madelinecameron/houseparty/internal/registry"

	"gopkg.in/yaml.v3"
)

//go:embed prices.yaml
var pricesYAML []byte

// Book maps provider -> size/plan slug -> monthly price (provider currency).
type Book map[string]map[string]float64

// DefaultBook parses the embedded price book.
func DefaultBook() (Book, error) {
	var b Book
	if err := yaml.Unmarshal(pricesYAML, &b); err != nil {
		return nil, fmt.Errorf("parse embedded price book: %w", err)
	}
	return b, nil
}

// price returns the monthly cost for a resource and whether it could be priced:
// the provider's inline figure when present, else a book lookup by size.
func (b Book) price(r providers.Resource) (float64, bool) {
	// A resource may stand for several identical machines — a Kubernetes
	// cluster is reported once but billed per node. Pricing it as one would
	// under-report by its node count.
	units := r.Units
	if units < 1 {
		units = 1
	}
	if r.MonthlyUSD > 0 {
		return r.MonthlyUSD * float64(units), true
	}
	if sizes, ok := b[r.Provider]; ok {
		if p, ok := sizes[r.Size]; ok {
			return p * float64(units), true
		}
	}
	return 0, false
}

// Line is one resource's contribution to the estimate.
type Line struct {
	Ref        string  `json:"ref,omitempty"` // "project/env/service"; empty for an orphan
	Provider   string  `json:"provider"`
	Name       string  `json:"name"`
	Kind       string  `json:"kind"`
	Size       string  `json:"size,omitempty"`
	MonthlyUSD float64 `json:"monthly_usd"`
	Priced     bool    `json:"priced"`
	Orphan     bool    `json:"orphan"`
}

// Report is the full estimate.
type Report struct {
	Lines     []Line             `json:"lines"`
	ByProject map[string]float64 `json:"by_project"`
	Orphans   []Line             `json:"orphans"`
	Unpriced  []Line             `json:"unpriced"`
	TotalUSD  float64            `json:"total_usd"`  // declared + orphan, priced only
	OrphanUSD float64            `json:"orphan_usd"` // priced orphans only
	Unchecked []string           `json:"unchecked,omitempty"`
}

// Estimate correlates scope against live provider resources. scope is what to
// price (one project, one env, or the whole registry); res is the live
// inventory already gathered by the provider sweep.
//
// claims is what the *whole* registry accounts for. It is separate from scope
// because the provider sweep is global: when scope is one project, another
// project's server is out of scope but emphatically not an orphan, and pricing
// it as one turns every scoped run into a false alarm. Nil means "nothing is
// claimed", so callers narrowing the scope must build it from the full
// registry — see registry.Own.
//
// An orphan is therefore a global fact — no manifest anywhere claims it — and
// is reported whatever the scope, since a resource belonging to no project
// cannot be scoped to one and is the case worth surfacing. Everything else in
// the report is scoped.
func Estimate(scope []*registry.Env, claims *registry.Ownership, res []providers.Resource, book Book) *Report {
	rep := &Report{ByProject: map[string]float64{}}
	if claims == nil {
		claims = registry.Own(nil)
	}

	inScope := map[string]bool{}
	for _, env := range scope {
		inScope[registry.Ref{Project: env.Project, Env: env.Env}.String()] = true
	}

	for _, r := range res {
		ref, owned := claims.Resource(r.Provider, r.ID)
		if owned && !inScope[registry.Ref{Project: ref.Project, Env: ref.Env}.String()] {
			continue // someone else's, and they are not the one being priced
		}

		monthly, priced := book.price(r)
		line := Line{
			Provider:   r.Provider,
			Name:       r.Name,
			Kind:       r.Kind,
			Size:       r.Size,
			MonthlyUSD: monthly,
			Priced:     priced,
			Orphan:     !owned,
		}
		if owned {
			line.Ref = ref.String()
			if priced {
				rep.ByProject[ref.Project] += monthly
			}
		}
		rep.Lines = append(rep.Lines, line)
		if !priced {
			rep.Unpriced = append(rep.Unpriced, line)
		}
		if !owned {
			rep.Orphans = append(rep.Orphans, line)
			if priced {
				rep.OrphanUSD += monthly
			}
		}
		if priced {
			rep.TotalUSD += monthly
		}
	}

	sortLines(rep.Lines)
	sortLines(rep.Orphans)
	sortLines(rep.Unpriced)
	return rep
}

// sortLines orders by monthly cost descending, then by name, so the biggest
// spend (and the most expensive orphan) is always on top.
func sortLines(ls []Line) {
	sort.SliceStable(ls, func(i, j int) bool {
		if ls[i].MonthlyUSD != ls[j].MonthlyUSD {
			return ls[i].MonthlyUSD > ls[j].MonthlyUSD
		}
		return ls[i].Name < ls[j].Name
	})
}
