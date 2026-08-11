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

	"houseparty/internal/providers"
	"houseparty/internal/registry"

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
	if r.MonthlyUSD > 0 {
		return r.MonthlyUSD, true
	}
	if sizes, ok := b[r.Provider]; ok {
		if p, ok := sizes[r.Size]; ok {
			return p, true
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

// Estimate correlates the given envs against live provider resources. envs is
// the scope (one project, one env, or the whole registry); res is the live
// inventory already gathered by the provider sweep.
func Estimate(envs []*registry.Env, res []providers.Resource, book Book) *Report {
	rep := &Report{ByProject: map[string]float64{}}

	// Index declared provider ids -> the service ref that owns them.
	owner := map[string]registry.Ref{} // "provider/id" -> ref
	for _, env := range envs {
		for _, svc := range env.Services {
			if svc.ProviderID != "" {
				owner[svc.Provider+"/"+svc.ProviderID] = registry.Ref{
					Project: env.Project, Env: env.Env, Service: svc.Name,
				}
			}
		}
	}

	for _, r := range res {
		monthly, priced := book.price(r)
		ref, owned := owner[r.Provider+"/"+r.ID]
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
