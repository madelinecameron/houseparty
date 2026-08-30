package registry

import (
	"strings"
	"testing"
)

func previewEnv() *Env {
	return &Env{
		Project: "acme", Env: "pr-123",
		Lifecycle: &Lifecycle{
			Kind: "preview", ExpiresAt: "2026-08-31T18:00:00Z", AutoReap: true,
			Reap: &Reap{Argv: []string{"render", "services", "delete", "srv-123"}},
		},
		Services: []*Service{{Name: "web", Role: RoleApp, Provider: "render", Connect: ConnectRenderSSH}},
	}
}

func TestValidateAcceptsPreviewLifecycle(t *testing.T) {
	if err := previewEnv().Validate(); err != nil {
		t.Fatal(err)
	}
}

func TestValidateRejectsAutomaticReapWithoutCommand(t *testing.T) {
	env := previewEnv()
	env.Lifecycle.Reap = nil
	err := env.Validate()
	if err == nil || !strings.Contains(err.Error(), "auto_reap") {
		t.Fatalf("error = %v", err)
	}
}

func TestValidateRejectsDisposableProd(t *testing.T) {
	env := previewEnv()
	env.Env = "prod"
	err := env.Validate()
	if err == nil || !strings.Contains(err.Error(), "prod cannot be disposable") {
		t.Fatalf("error = %v", err)
	}
}
