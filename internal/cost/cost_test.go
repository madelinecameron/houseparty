package cost

import (
	"testing"

	"github.com/madelinecameron/houseparty/internal/providers"
	"github.com/madelinecameron/houseparty/internal/registry"
)

func testBook() Book {
	return Book{
		"vultr":  {"vc2-1c-1gb": 5.00},
		"render": {"starter": 7.00},
	}
}

// env builds a one-env registry slice with the given services.
func env(project, environ string, svcs ...*registry.Service) []*registry.Env {
	return []*registry.Env{{Project: project, Env: environ, Services: svcs}}
}

func svc(name, provider, id string) *registry.Service {
	return &registry.Service{Name: name, Provider: provider, ProviderID: id}
}

func TestEstimate_DefaultBookParses(t *testing.T) {
	if _, err := DefaultBook(); err != nil {
		t.Fatalf("embedded price book must parse: %v", err)
	}
}

func TestEstimate_AttributesByProviderID(t *testing.T) {
	envs := env("acme", "prod", svc("web", "hetzner", "42"))
	res := []providers.Resource{
		{Provider: "hetzner", ID: "42", Name: "acme-prod-web", Kind: "server", Size: "cx22", MonthlyUSD: 4.5},
	}
	rep := Estimate(envs, registry.Own(envs), res, testBook())

	if got := rep.ByProject["acme"]; got != 4.5 {
		t.Fatalf("acme spend = %v, want 4.5", got)
	}
	if rep.TotalUSD != 4.5 {
		t.Fatalf("total = %v, want 4.5", rep.TotalUSD)
	}
	if len(rep.Orphans) != 0 {
		t.Fatalf("expected no orphans, got %d", len(rep.Orphans))
	}
	if rep.Lines[0].Ref != "acme/prod/web" {
		t.Fatalf("ref = %q, want acme/prod/web", rep.Lines[0].Ref)
	}
}

func TestEstimate_OrphanDetectionAndPricing(t *testing.T) {
	// One declared, one live-but-unreferenced (orphan), priced from the book.
	envs := env("acme", "prod", svc("web", "hetzner", "42"))
	res := []providers.Resource{
		{Provider: "hetzner", ID: "42", Name: "web", Kind: "server", MonthlyUSD: 4.5},
		{Provider: "vultr", ID: "abc", Name: "forgotten-box", Kind: "server", Size: "vc2-1c-1gb"},
	}
	rep := Estimate(envs, registry.Own(envs), res, testBook())

	if len(rep.Orphans) != 1 {
		t.Fatalf("expected 1 orphan, got %d", len(rep.Orphans))
	}
	o := rep.Orphans[0]
	if o.Name != "forgotten-box" || o.MonthlyUSD != 5.00 || !o.Priced {
		t.Fatalf("orphan mispriced: %+v", o)
	}
	if rep.OrphanUSD != 5.00 {
		t.Fatalf("orphan total = %v, want 5.00", rep.OrphanUSD)
	}
	// Total includes both the declared and the orphaned resource.
	if rep.TotalUSD != 9.50 {
		t.Fatalf("total = %v, want 9.50", rep.TotalUSD)
	}
	// Orphan spend must not be attributed to any project.
	if _, ok := rep.ByProject["forgotten-box"]; ok {
		t.Fatal("orphan leaked into ByProject")
	}
}

func TestEstimate_UnpricedNeverCountedAsZeroSilently(t *testing.T) {
	envs := env("acme", "prod", svc("cache", "vultr", "xyz"))
	res := []providers.Resource{
		// Size not in the book and no inline price → unpriced.
		{Provider: "vultr", ID: "xyz", Name: "cache", Kind: "server", Size: "vc2-99c-huge"},
	}
	rep := Estimate(envs, registry.Own(envs), res, testBook())

	if len(rep.Unpriced) != 1 {
		t.Fatalf("expected 1 unpriced, got %d", len(rep.Unpriced))
	}
	if rep.Unpriced[0].Priced {
		t.Fatal("unpriced line must have Priced=false")
	}
	if rep.TotalUSD != 0 {
		t.Fatalf("unpriced resource must not add to total, got %v", rep.TotalUSD)
	}
	// It is still attributed structurally (has a Ref) even without a price.
	if rep.Lines[0].Ref != "acme/prod/cache" {
		t.Fatalf("ref = %q", rep.Lines[0].Ref)
	}
	if rep.ByProject["acme"] != 0 {
		t.Fatalf("unpriced must contribute 0 to project spend, got %v", rep.ByProject["acme"])
	}
}

func TestEstimate_InlinePriceBeatsBook(t *testing.T) {
	// A resource with both an inline price and a book entry uses the inline one.
	envs := env("p", "prod", svc("s", "vultr", "1"))
	res := []providers.Resource{
		{Provider: "vultr", ID: "1", Name: "s", Size: "vc2-1c-1gb", MonthlyUSD: 6.00},
	}
	rep := Estimate(envs, registry.Own(envs), res, testBook())
	if rep.TotalUSD != 6.00 {
		t.Fatalf("inline price should win: total = %v, want 6.00", rep.TotalUSD)
	}
}

func TestEstimate_DeclaredButGoneContributesNothing(t *testing.T) {
	// Service declares a provider_id that no live resource matches (reconcile
	// would flag this as an error). Cost simply attributes nothing to it.
	envs := env("acme", "prod", svc("web", "hetzner", "gone"))
	rep := Estimate(envs, registry.Own(envs), nil, testBook())

	if rep.TotalUSD != 0 || len(rep.Lines) != 0 {
		t.Fatalf("a declared-but-absent resource must contribute nothing: %+v", rep)
	}
	if len(rep.Orphans) != 0 {
		t.Fatal("no live resources means no orphans")
	}
}

func TestEstimate_OrphansSortedByCostDescending(t *testing.T) {
	res := []providers.Resource{
		{Provider: "vultr", ID: "a", Name: "cheap", Size: "vc2-1c-1gb"}, // 5.00
		{Provider: "render", ID: "b", Name: "mid", Size: "starter"},     // 7.00
		{Provider: "hetzner", ID: "c", Name: "pricey", MonthlyUSD: 20},  // 20.00
	}
	rep := Estimate(nil, registry.Own(nil), res, testBook())
	if len(rep.Orphans) != 3 {
		t.Fatalf("expected 3 orphans, got %d", len(rep.Orphans))
	}
	if rep.Orphans[0].Name != "pricey" || rep.Orphans[2].Name != "cheap" {
		t.Fatalf("orphans not sorted by cost desc: %v, %v", rep.Orphans[0].Name, rep.Orphans[2].Name)
	}
}

// Scoping to one project must not turn every other project's resources into
// orphans. The provider sweep is global, so a scoped estimate sees resources
// it is not pricing; those belong to someone, and calling them orphans made
// `houseparty cost <project>` report the rest of the fleet as a money leak.
func TestEstimate_ScopeDoesNotOrphanOtherProjects(t *testing.T) {
	acme := env("acme", "prod", svc("web", "vultr", "1"))
	globex := env("globex", "prod", svc("web", "vultr", "2"))
	all := append(append([]*registry.Env{}, acme...), globex...)

	res := []providers.Resource{
		{Provider: "vultr", ID: "1", Name: "acme-web", Kind: "server", Size: "vc2-1c-1gb"},
		{Provider: "vultr", ID: "2", Name: "globex-web", Kind: "server", Size: "vc2-1c-1gb"},
		{Provider: "vultr", ID: "9", Name: "forgotten", Kind: "server", Size: "vc2-1c-1gb"},
	}

	rep := Estimate(acme, registry.Own(all), res, testBook())

	if len(rep.Orphans) != 1 {
		t.Fatalf("expected exactly the unclaimed resource as an orphan, got %d: %+v", len(rep.Orphans), rep.Orphans)
	}
	if rep.Orphans[0].Name != "forgotten" {
		t.Fatalf("orphan = %q, want forgotten", rep.Orphans[0].Name)
	}
	// globex is owned but out of scope: not priced, not attributed, not listed.
	if _, ok := rep.ByProject["globex"]; ok {
		t.Error("out-of-scope project leaked into ByProject")
	}
	for _, l := range rep.Lines {
		if l.Name == "globex-web" {
			t.Error("out-of-scope resource leaked into Lines")
		}
	}
	// acme ($5) + the true orphan ($5); globex's $5 is excluded.
	if rep.TotalUSD != 10.00 {
		t.Fatalf("total = %v, want 10.00 (scoped spend + true orphan)", rep.TotalUSD)
	}
	if rep.ByProject["acme"] != 5.00 {
		t.Fatalf("acme = %v, want 5.00", rep.ByProject["acme"])
	}
}

// A resource standing for several identical machines must price as all of them.
// A Kubernetes cluster is reported once but billed per node; pricing it as one
// under-reports by its node count — for a 2-node cluster, by half.
func TestEstimate_PricesMultiUnitResources(t *testing.T) {
	envs := env("clawband", "prod", svc("cluster", "vultr", "c1"))
	res := []providers.Resource{
		{Provider: "vultr", ID: "c1", Name: "acme-prod-cluster", Kind: "kubernetes", Size: "vc2-1c-1gb", Units: 2},
	}
	rep := Estimate(envs, registry.Own(envs), res, testBook())

	if got := rep.ByProject["clawband"]; got != 10.00 {
		t.Fatalf("2 nodes at $5.00 = %v, want 10.00", got)
	}
	if rep.TotalUSD != 10.00 {
		t.Fatalf("total = %v, want 10.00", rep.TotalUSD)
	}
}
