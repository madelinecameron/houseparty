package shellquote

import (
	"os/exec"
	"strings"
	"testing"
)

func TestJoinKeepsBoundaries(t *testing.T) {
	got := Join([]string{"sh", "-c", "cd /srv/a b && pwd"})
	want := `'sh' '-c' 'cd /srv/a b && pwd'`
	if got != want {
		t.Errorf("Join = %s, want %s", got, want)
	}
}

func TestJoinEscapesSingleQuotes(t *testing.T) {
	got := Join([]string{"echo", "it's"})
	want := `'echo' 'it'\''s'`
	if got != want {
		t.Errorf("Join = %s, want %s", got, want)
	}
}

// The contract is not the string, it is what a shell does with it: joining an
// argv and letting sh re-split it must give back the same argv. This is the
// assertion that would have caught the ssh bug.
func TestRoundTripsThroughARealShell(t *testing.T) {
	argvs := [][]string{
		{"pwd"},
		{"cat", "/srv/app/REVISION"},
		{"sh", "-c", "cd /srv/app && docker compose pull && docker compose up -d"},
		{"sh", "-c", "cd /srv/my app && pwd"},
		{"echo", "it's", "$HOME", "*", "a\tb", "back\\slash", ""},
		{"docker", "inspect", "--format", `{{ index .Config.Labels "org.opencontainers.image.revision" }}`, "web"},
	}
	for _, argv := range argvs {
		// printf %s\0 prints each argument the shell actually parsed.
		script := "printf '%s\\0' " + Join(argv)
		out, err := exec.Command("/bin/sh", "-c", script).Output()
		if err != nil {
			t.Fatalf("sh -c %q: %v", script, err)
		}
		got := strings.Split(strings.TrimSuffix(string(out), "\x00"), "\x00")
		if len(got) != len(argv) {
			t.Errorf("argv %q came back as %d words %q, want %d", argv, len(got), got, len(argv))
			continue
		}
		for i := range argv {
			if got[i] != argv[i] {
				t.Errorf("argv %q: element %d came back %q, want %q", argv, i, got[i], argv[i])
			}
		}
	}
}
