package stack

import (
	"strings"
	"testing"
)

func TestBuiltinStandardWebLoads(t *testing.T) {
	names := List("")
	found := false
	for _, n := range names {
		if n == "standard-web" {
			found = true
		}
	}
	if !found {
		t.Fatalf("standard-web not in builtin list: %v", names)
	}
	if _, err := Load("standard-web", ""); err != nil {
		t.Fatalf("load: %v", err)
	}
}

func TestRenderSubstitutes(t *testing.T) {
	st, err := Load("standard-web", "")
	if err != nil {
		t.Fatal(err)
	}
	r, err := st.Render(Vars{
		Project: "acme", Env: "prod", Hostname: "acme-prod-web",
		TSAuthKey: "tskey-abc", TSTags: "tag:acme,tag:prod",
	})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(r.Bootstrap, "${project}") || strings.Contains(r.Bootstrap, "${tsauthkey}") {
		t.Fatal("bootstrap still contains unsubstituted placeholders")
	}
	if !strings.Contains(r.Bootstrap, "tskey-abc") {
		t.Fatal("auth key not substituted")
	}
	if r.Env.Project != "acme" || r.Env.Env != "prod" || r.Env.Stack != "standard-web" {
		t.Fatalf("env = %+v", r.Env)
	}
	// Scaffolded services should point at the new host and carry rendered tags.
	web := r.Env.Find("web")
	if web == nil || web.Host != "acme-prod-web" {
		t.Fatalf("web service = %+v", web)
	}
	for _, tag := range web.Tags {
		if strings.Contains(tag, "${") {
			t.Fatalf("tag not substituted: %q", tag)
		}
	}
	if web.Deploy == nil || web.Deploy.Path != "/srv/acme" {
		t.Fatalf("deploy path not substituted: %+v", web.Deploy)
	}
}

func TestRenderRequiresProjectEnv(t *testing.T) {
	st, _ := Load("standard-web", "")
	if _, err := st.Render(Vars{Project: "x"}); err == nil {
		t.Fatal("expected error when env missing")
	}
}

func TestUnknownStack(t *testing.T) {
	if _, err := Load("does-not-exist", ""); err == nil {
		t.Fatal("expected error for unknown stack")
	}
}
