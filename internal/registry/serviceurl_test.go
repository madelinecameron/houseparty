package registry

import (
	"strings"
	"testing"
)

func TestServiceURLComesFromTheHealthCheck(t *testing.T) {
	r := &Registry{Envs: []*Env{{Project: "ops", Env: "prod", Services: []*Service{
		{Name: "mailbox", Health: &Health{HTTP: "https://mailbox.example.net/healthz"}},
		{Name: "metrics", Health: &Health{HTTP: "https://core.example.net:8428/health"}},
	}}}}
	for name, want := range map[string]string{
		"mailbox": "https://mailbox.example.net",
		"metrics": "https://core.example.net:8428",
	} {
		got, err := r.ServiceURL(name)
		if err != nil || got != want {
			t.Errorf("ServiceURL(%q) = %q, %v; want %q", name, got, err, want)
		}
	}
}

func TestServiceURLNeedsExactlyOneService(t *testing.T) {
	r := &Registry{Envs: []*Env{
		{Project: "ops", Env: "prod", Services: []*Service{{Name: "mailbox", Health: &Health{HTTP: "https://a.example.net/healthz"}}}},
		{Project: "ops", Env: "dev", Services: []*Service{{Name: "mailbox", Health: &Health{HTTP: "https://b.example.net/healthz"}}}},
	}}
	if _, err := r.ServiceURL("mailbox"); err == nil || !strings.Contains(err.Error(), "ops/prod/mailbox, ops/dev/mailbox") {
		t.Errorf("two mailboxes: err = %v", err)
	}
	if _, err := r.ServiceURL("metrics"); err == nil || !strings.Contains(err.Error(), "no service named metrics") {
		t.Errorf("no metrics: err = %v", err)
	}
}
