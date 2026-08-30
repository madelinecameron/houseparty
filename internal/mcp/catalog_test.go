package mcp

import (
	"strings"
	"testing"
)

// The catalog's value to an agent is that it is predictable: every name is
// houseparty_<family>_<operation>, every description opens with a class marker,
// and every advertised tool actually dispatches. These held by convention once
// and drifted — two tools carried _command/_plan suffixes the other seven did
// not, and the dev family split its operations on no stated rule. They are
// tested now so the next tool cannot be added inconsistently by accident.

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
	for _, def := range toolDefs() {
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
	for _, def := range toolDefs() {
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
	for _, def := range toolDefs() {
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
		"houseparty_register":    true,
		"houseparty_dev_run":     true,
		"houseparty_auth_add":    true,
		"houseparty_auth_worked": true,
	}
	got := map[string]bool{}
	for _, def := range toolDefs() {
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
	for _, def := range toolDefs() {
		desc, _ := def["description"].(string)
		annotations, _ := def["annotations"].(map[string]any)
		got, _ := annotations["readOnlyHint"].(bool)
		want := strings.HasPrefix(desc, classRead) || strings.HasPrefix(desc, classPlan)
		if got != want {
			t.Errorf("%s: readOnlyHint = %v, want %v", toolName(t, def), got, want)
		}
	}
}
