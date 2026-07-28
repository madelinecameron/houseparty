package cli

import (
	"reflect"
	"testing"
)

func TestSplitArgsGlobalFlagInEitherPosition(t *testing.T) {
	cases := []struct {
		name         string
		args         []string
		global, rest []string
	}{
		{
			name:   "flag before subcommand",
			args:   []string{"--json", "ls"},
			global: []string{"--json"},
			rest:   []string{"ls"},
		},
		{
			name:   "flag after subcommand (the dashboard/doc form)",
			args:   []string{"ls", "--json"},
			global: []string{"--json"},
			rest:   []string{"ls"},
		},
		{
			name:   "flag after subcommand and its positional",
			args:   []string{"ls", "acme", "--json"},
			global: []string{"--json"},
			rest:   []string{"ls", "acme"},
		},
		{
			name:   "registry with value in trailing position",
			args:   []string{"ls", "--registry", "/tmp/reg", "--json"},
			global: []string{"--registry", "/tmp/reg", "--json"},
			rest:   []string{"ls"},
		},
		{
			name:   "registry=value form",
			args:   []string{"status", "--registry=/tmp/reg"},
			global: []string{"--registry=/tmp/reg"},
			rest:   []string{"status"},
		},
		{
			name:   "dash-dash terminator keeps trailing flags for the subcommand",
			args:   []string{"run", "web", "prod", "--", "echo", "--json"},
			global: nil,
			rest:   []string{"run", "web", "prod", "--", "echo", "--json"},
		},
		{
			name:   "unknown flag stays with the subcommand",
			args:   []string{"ls", "-x"},
			global: nil,
			rest:   []string{"ls", "-x"},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			global, rest := splitArgs(tc.args)
			if !reflect.DeepEqual(global, tc.global) {
				t.Errorf("global = %#v, want %#v", global, tc.global)
			}
			if !reflect.DeepEqual(rest, tc.rest) {
				t.Errorf("rest = %#v, want %#v", rest, tc.rest)
			}
		})
	}
}
