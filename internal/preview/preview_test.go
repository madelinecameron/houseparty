package preview

import (
	"testing"
	"time"

	"github.com/madelinecameron/houseparty/internal/registry"
)

func TestListEvaluatesAndSortsPreviews(t *testing.T) {
	now := time.Date(2026, 8, 29, 12, 0, 0, 0, time.UTC)
	reg := &registry.Registry{Root: "/registry", Envs: []*registry.Env{
		{Project: "future", Env: "preview-2", Lifecycle: &registry.Lifecycle{
			Kind: "preview", ExpiresAt: now.Add(time.Hour).Format(time.RFC3339),
		}},
		{Project: "expired", Env: "preview-1", Lifecycle: &registry.Lifecycle{
			Kind: "preview", ExpiresAt: now.Add(-time.Hour).Format(time.RFC3339), AutoReap: true,
			Reap: &registry.Reap{Argv: []string{"render", "services", "delete", "srv-1"}, Dir: "ops"},
		}},
	}}

	got, err := List(reg, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].State != StateExpired || got[1].State != StateActive {
		t.Fatalf("entries = %#v", got)
	}
	if got[0].Dir != "/registry/ops" {
		t.Fatalf("dir = %q", got[0].Dir)
	}
	if expired := Expired(got, true); len(expired) != 1 || expired[0].Project != "expired" {
		t.Fatalf("expired = %#v", expired)
	}
}
