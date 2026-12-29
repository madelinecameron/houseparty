package mcp

import (
	"strings"
	"testing"
)

func allToolDefs() []map[string]any {
	s := Server{Permissions: Permissions{
		RegistryWrites: true, WorktreeReads: true, LocalExec: true, LiveInventory: true,
	}}
	return s.toolDefs()
}

func toolName(t *testing.T, def map[string]any) string {
	t.Helper()
	name, ok := def["name"].(string)
	if !ok {
		t.Fatalf("tool def has no string name: %#v", def)
	}
	return name
}

func TestEveryToolDeclaresItsClass(t *testing.T) {
	classes := []string{classRead, classPlan, classAct}
	for _, def := range allToolDefs() {
		name := toolName(t, def)
		desc, _ := def["description"].(string)
		found := ""
		for _, c := range classes {
			if strings.HasPrefix(desc, c) {
				found = c
				break
			}
		}
		if found == "" {
			t.Errorf("%s: description must open with %s, %s or %s; got %.30q",
				name, classRead, classPlan, classAct, desc)
		}
	}
}

func TestToolNamesFollowTheNamingRule(t *testing.T) {
	for _, def := range allToolDefs() {
		name := toolName(t, def)
		if !strings.HasPrefix(name, "houseparty_") {
			t.Errorf("%s: every tool is namespaced houseparty_", name)
		}
		// The suffixes that used to encode plan-vs-execute are the marker's job
		// now; a name carrying one again means the two conventions have split.
		for _, banned := range []string{"_command", "_plan"} {
			if strings.HasSuffix(name, banned) {
				t.Errorf("%s: drop the %q suffix — the class marker states this", name, banned)
			}
		}
	}
}

func TestEveryAdvertisedToolDispatches(t *testing.T) {
	s := testServer(t)
	for _, def := range s.toolDefs() {
		name := toolName(t, def)
		// Empty args: most tools will fail validation, which is fine. The bug
		// this catches is an advertised name no dispatch arm answers to.
		_, err := s.dispatch(name, []byte(`{}`))
		if err != nil && strings.Contains(err.Error(), "unknown tool") {
			t.Errorf("%s is advertised but not dispatched", name)
		}
	}
}

func TestActingToolsAreTheExpectedFew(t *testing.T) {
	// A tool moving into [act] is a real change in what an agent may do
	// unprompted, so the set is pinned rather than merely counted.
	want := map[string]bool{
		"houseparty_register": true,
		"houseparty_dev_run":  true,
	}
	got := map[string]bool{}
	for _, def := range allToolDefs() {
		desc, _ := def["description"].(string)
		if strings.HasPrefix(desc, classAct) {
			got[toolName(t, def)] = true
		}
	}
	for name := range want {
		if !got[name] {
			t.Errorf("%s is no longer marked [act]", name)
		}
	}
	for name := range got {
		if !want[name] {
			t.Errorf("%s is newly marked [act] — is that intended?", name)
		}
	}
}

func TestReadAndPlanToolsDeclareReadOnlyHint(t *testing.T) {
	for _, def := range allToolDefs() {
		desc, _ := def["description"].(string)
		annotations, _ := def["annotations"].(map[string]any)
		got, _ := annotations["readOnlyHint"].(bool)
		want := strings.HasPrefix(desc, classRead) || strings.HasPrefix(desc, classPlan)
		if got != want {
			t.Errorf("%s: readOnlyHint = %v, want %v", toolName(t, def), got, want)
		}
	}
}

func TestToolPermissions(t *testing.T) {
	defaultNames := []string{"ls", "find", "join", "deploy", "provenance", "previews", "reap"}
	optionalNames := []string{"register", "dev_list", "dev_check", "dev_run", "status", "cost"}
	removedNames := []string{"auth_get", "auth_add", "auth_worked", "fleet"}
	for _, tc := range []struct {
		name        string
		permissions Permissions
		enabled     []string
	}{
		{name: "default"},
		{name: "registry writes", permissions: Permissions{RegistryWrites: true}, enabled: []string{"register"}},
		{name: "working copy reads", permissions: Permissions{WorktreeReads: true}, enabled: []string{"dev_list", "dev_check"}},
		{name: "local execution", permissions: Permissions{LocalExec: true}, enabled: []string{"dev_run"}},
		{name: "live inventory", permissions: Permissions{LiveInventory: true}, enabled: []string{"status", "cost"}},
		{name: "all", permissions: Permissions{RegistryWrites: true, WorktreeReads: true, LocalExec: true, LiveInventory: true}, enabled: optionalNames},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := &Server{Permissions: tc.permissions}
			want := map[string]bool{}
			for _, group := range [][]string{defaultNames, tc.enabled} {
				for _, name := range group {
					want["houseparty_"+name] = true
				}
			}

			list := roundtrip(t, s, `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`)
			defs := list[1]["result"].(map[string]any)["tools"].([]any)
			for _, def := range defs {
				name := toolName(t, def.(map[string]any))
				if !want[name] {
					t.Errorf("unexpected advertised tool %s", name)
				}
				delete(want, name)
			}
			for name := range want {
				t.Errorf("missing advertised tool %s", name)
			}

			enabled := map[string]bool{}
			for _, name := range tc.enabled {
				enabled[name] = true
			}
			for _, group := range [][]string{optionalNames, removedNames} {
				for _, name := range group {
					if enabled[name] {
						continue
					}
					// The server has no config. Denial must happen before dispatch
					// can read the registry or carry out an action.
					request := `{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"houseparty_` + name + `","arguments":{}}}`
					response := roundtrip(t, s, request)
					result := response[1]["result"].(map[string]any)
					body := result["content"].([]any)[0].(map[string]any)["text"].(string)
					if result["isError"] != true || (!strings.Contains(body, "requires --allow-") && !strings.Contains(body, "unknown tool")) {
						t.Errorf("direct call to %s was not denied: %v", name, result)
					}
				}
			}
		})
	}
}
