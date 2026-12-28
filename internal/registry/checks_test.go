package registry

import (
	"encoding/json"
	"strings"
	"testing"
)

func checksManifest(checks string) string {
	return `
project: p
env: prod
services:
  - name: api
    connect: ssh
    host: p-prod
    user: deploy
    checks:
` + checks
}

func loadChecks(t *testing.T, checks string) (*Registry, error) {
	t.Helper()
	root := t.TempDir()
	writeManifest(t, root, "p/prod.yaml", checksManifest(checks))
	return Load(root)
}

// A valid check loads, keeps its fields, and is listed by `ls --json`, which
// encodes the loaded envs.
func TestChecksLoadAndListInJSON(t *testing.T) {
	reg, err := loadChecks(t, `
      weekly-review-dry-run:
        cmd: python3 weekly_review.py --dry-run
        timeout: 60s
      as-root:
        cmd: systemctl is-active api
        user: root
`)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	s := reg.Envs[0].Find("api")
	c := s.Checks["weekly-review-dry-run"]
	if c == nil || c.Cmd != "python3 weekly_review.py --dry-run" || c.Timeout != "60s" || c.User != "" {
		t.Fatalf("check = %+v", c)
	}
	if got := s.Checks["as-root"].User; got != "root" {
		t.Fatalf("as-root user = %q, want root", got)
	}
	out, err := json.Marshal(reg.Envs)
	if err != nil {
		t.Fatal(err)
	}
	want := `"checks":{"as-root":{"cmd":"systemctl is-active api","user":"root"},"weekly-review-dry-run":{"cmd":"python3 weekly_review.py --dry-run","timeout":"60s"}}`
	if !strings.Contains(string(out), want) {
		t.Fatalf("json = %s\nwant it to contain %s", out, want)
	}
}

func TestChecksRefused(t *testing.T) {
	cases := []struct {
		name, checks, want string
	}{
		{"empty command", `
      empty:
        cmd: "  "
`, `check "empty": cmd required`},
		{"missing command", `
      bare:
        timeout: 60s
`, `check "bare": cmd required`},
		{"duplicate name", `
      twice:
        cmd: "true"
      twice:
        cmd: "false"
`, `"twice" already defined`},
		{"time limit over 5 minutes", `
      slow:
        cmd: "true"
        timeout: 5m1s
`, `check "slow": timeout 5m1s is over the 5m0s limit`},
		{"time limit not a duration", `
      odd:
        cmd: "true"
        timeout: soon
`, `check "odd": timeout "soon" must be a duration`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			_, err := loadChecks(t, tc.checks)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tc.want)
			}
		})
	}
}

func TestCheckTimeoutOfExactlyFiveMinutesIsAllowed(t *testing.T) {
	if _, err := loadChecks(t, `
      slow:
        cmd: "true"
        timeout: 5m
`); err != nil {
		t.Fatalf("load: %v", err)
	}
}
