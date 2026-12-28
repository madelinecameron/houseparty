package registry

import (
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

func TestDeployMigrations(t *testing.T) {
	for _, tc := range []struct {
		yaml    string
		none    bool
		globs   []string
		matches map[string]bool
	}{
		{yaml: "none", none: true, matches: map[string]bool{"db/migrations/1.sql": false}},
		{yaml: "[db/migrations, 'schema/*.sql']", globs: []string{"db/migrations", "schema/*.sql"}, matches: map[string]bool{
			"db/migrations/0001_init.sql": true, "schema/users.sql": true, "schema/x/users.sql": false, "db/seed.sql": false,
		}},
	} {
		var d Deploy
		if err := yaml.Unmarshal([]byte("method: files\nmigrations: "+tc.yaml), &d); err != nil {
			t.Fatalf("%s: %v", tc.yaml, err)
		}
		m := d.Migrations
		if m == nil || m.None != tc.none || strings.Join(m.Globs, ",") != strings.Join(tc.globs, ",") {
			t.Fatalf("%s: got %+v", tc.yaml, m)
		}
		for file, want := range tc.matches {
			if got := m.Matches(file); got != want {
				t.Errorf("%s: Matches(%q) = %v, want %v", tc.yaml, file, got, want)
			}
		}
	}
	var d Deploy
	if err := yaml.Unmarshal([]byte("method: files\nmigrations: all"), &d); err == nil {
		t.Fatal("a scalar other than none accepted")
	}
}

func TestValidateDeployMigrations(t *testing.T) {
	for _, tc := range []struct {
		m    *Migrations
		want string
	}{
		{&Migrations{None: true}, ""},
		{&Migrations{Globs: []string{"db/*"}}, ""},
		{&Migrations{}, "list at least one"},
		{&Migrations{Globs: []string{"db/["}}, "not a path glob"},
		{&Migrations{Globs: []string{"./db/migrations/*.sql"}}, "relative to the repo root"},
		{&Migrations{Globs: []string{"/db/migrations"}}, "relative to the repo root"},
		{&Migrations{Globs: []string{"db/migrations/"}}, "relative to the repo root"},
		{&Migrations{Globs: []string{"db/./migrations"}}, "relative to the repo root"},
		{&Migrations{Globs: []string{"db/../migrations"}}, "relative to the repo root"},
		{&Migrations{Globs: []string{"../migrations"}}, "relative to the repo root"},
		{&Migrations{Globs: []string{"."}}, "relative to the repo root"},
	} {
		var got []string
		validateMigrations(func(f string, a ...any) { got = append(got, f) }, &Service{Deploy: &Deploy{Migrations: tc.m}}, "s")
		if (tc.want == "") != (len(got) == 0) || (tc.want != "" && !strings.Contains(strings.Join(got, ";"), tc.want)) {
			t.Errorf("%+v: problems %v, want %q", tc.m, got, tc.want)
		}
	}
}
