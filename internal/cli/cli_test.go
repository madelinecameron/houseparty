package cli

import (
	"reflect"
	"testing"
)

func TestExtractModifiers(t *testing.T) {
	cases := []struct {
		name       string
		in         []string
		wantGlobal []string
		wantRest   []string
	}{
		{
			name:       "trailing dry-run is pulled out",
			in:         []string{"acme", "prod", "--dry-run"},
			wantGlobal: []string{"--dry-run"},
			wantRest:   []string{"acme", "prod"},
		},
		{
			name:       "trailing json and dry-run together",
			in:         []string{"acme", "prod", "web", "--dry-run", "--json"},
			wantGlobal: []string{"--dry-run", "--json"},
			wantRest:   []string{"acme", "prod", "web"},
		},
		{
			name:       "no modifiers leaves args untouched",
			in:         []string{"acme", "prod"},
			wantGlobal: nil,
			wantRest:   []string{"acme", "prod"},
		},
		{
			name:       "registry with a separate value is consumed as a pair",
			in:         []string{"ls", "--registry", "/tmp/reg"},
			wantGlobal: []string{"--registry", "/tmp/reg"},
			wantRest:   []string{"ls"},
		},
		{
			name:       "registry with = form is a single token",
			in:         []string{"ls", "--registry=/tmp/reg"},
			wantGlobal: []string{"--registry=/tmp/reg"},
			wantRest:   []string{"ls"},
		},
		{
			name:       "a subcommand-specific flag is left in place",
			in:         []string{"acme", "--orphans"},
			wantGlobal: nil,
			wantRest:   []string{"acme", "--orphans"},
		},
		{
			name:       "per-command help is left in place",
			in:         []string{"--help"},
			wantGlobal: nil,
			wantRest:   []string{"--help"},
		},
		{
			name:       "everything after -- is passthrough, including its own flags",
			in:         []string{"web", "--", "echo", "--json"},
			wantGlobal: nil,
			wantRest:   []string{"web", "--", "echo", "--json"},
		},
		{
			name:       "a modifier before -- is pulled, one after is not",
			in:         []string{"web", "--dry-run", "--", "run", "--json"},
			wantGlobal: []string{"--dry-run"},
			wantRest:   []string{"web", "--", "run", "--json"},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			gotGlobal, gotRest := extractModifiers(c.in)
			if !reflect.DeepEqual(gotGlobal, c.wantGlobal) {
				t.Errorf("global = %v, want %v", gotGlobal, c.wantGlobal)
			}
			if !reflect.DeepEqual(gotRest, c.wantRest) {
				t.Errorf("rest = %v, want %v", gotRest, c.wantRest)
			}
		})
	}
}

func TestSplitArgsLeadingUnchanged(t *testing.T) {
	global, rest := splitArgs([]string{"--dry-run", "join", "acme", "prod"})
	if !reflect.DeepEqual(global, []string{"--dry-run"}) {
		t.Errorf("leading global = %v", global)
	}
	if !reflect.DeepEqual(rest, []string{"join", "acme", "prod"}) {
		t.Errorf("rest = %v", rest)
	}
}
