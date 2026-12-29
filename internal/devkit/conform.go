package devkit

import (
	"bufio"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"
)

// Finding is one thing wrong with a repository's conformance.
type Finding struct {
	Verb string `json:"verb,omitempty"`
	What string `json:"what"`
	Why  string `json:"why"`
}

// Report is the result of checking one repository.
type Report struct {
	Path     string    `json:"path"`
	HasMake  bool      `json:"has_makefile"`
	Targets  []string  `json:"targets"`
	Missing  []string  `json:"missing"`
	Findings []Finding `json:"findings,omitempty"`
	Behaved  bool      `json:"behaviour_checked"`
}

// Conforms reports whether the repository can be driven by an agent at all:
// every required verb is present and nothing structural is wrong.
func (r Report) Conforms() bool { return r.HasMake && len(r.Missing) == 0 && len(r.Findings) == 0 }

var targetRe = regexp.MustCompile(`^([a-zA-Z][a-zA-Z0-9_.-]*)\s*:`)

// Targets reads the Makefile's declared targets.
//
// Parsed from the file rather than asked of make, because `make -qp` runs
// includes and can execute shell in the process of answering — reading is the
// only way to inspect a repository you have not decided to trust yet.
func Targets(dir string) ([]string, bool, error) {
	body, exists, err := readMakefile(dir)
	if err != nil || !exists {
		return nil, exists, err
	}
	targets, err := makeTargets(string(body))
	return targets, true, err
}

func readMakefile(dir string) ([]byte, bool, error) {
	for _, name := range []string{"GNUmakefile", "makefile", "Makefile"} {
		path := filepath.Join(dir, name)
		info, err := os.Stat(path)
		if os.IsNotExist(err) {
			continue
		}
		if err != nil {
			return nil, false, err
		}
		if !info.Mode().IsRegular() {
			return nil, false, fmt.Errorf("%s is not a regular file", path)
		}
		body, err := os.ReadFile(path)
		return body, true, err
	}
	return nil, false, nil
}

func makeTargets(body string) ([]string, error) {
	seen := map[string]bool{}
	var out []string
	sc := bufio.NewScanner(strings.NewReader(body))
	for sc.Scan() {
		line := sc.Text()
		if strings.HasPrefix(line, "\t") || strings.HasPrefix(strings.TrimSpace(line), "#") {
			continue
		}
		m := targetRe.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		name := m[1]
		// .PHONY and friends are declarations, not targets anyone runs.
		if strings.HasPrefix(name, ".") || seen[name] {
			continue
		}
		seen[name] = true
		out = append(out, name)
	}
	return out, sc.Err()
}

// Check inspects a repository statically: does it declare the contract, and
// does the Makefile show any of the mistakes the contract exists to prevent.
//
// Static analysis only. Whether `up` genuinely blocks until ready cannot be
// read off a file — see CheckBehaviour, which is a different and much more
// expensive question.
func Check(dir string) (Report, error) {
	rep := Report{Path: dir}
	body, has, err := readMakefile(dir)
	if err != nil {
		return rep, err
	}
	rep.HasMake = has
	if !has {
		rep.Missing = Names()
		rep.Findings = append(rep.Findings, Finding{
			What: "no Makefile",
			Why:  "an agent has no way in; this is the whole problem the contract exists to fix",
		})
		return rep, nil
	}

	source := string(body)
	rep.Targets, err = makeTargets(source)
	if err != nil {
		return rep, err
	}
	present := map[string]bool{}
	for _, t := range rep.Targets {
		present[t] = true
	}
	for _, v := range Required() {
		if !present[v.Name] {
			rep.Missing = append(rep.Missing, v.Name)
		}
	}

	rep.Findings = append(rep.Findings, smells(source, present)...)
	return rep, nil
}

// smells looks for the specific mistakes the verb contracts warn about. Each
// one is a false-conformance case: the target exists, so a checker that only
// counted names would pass it, and the agent would then be misled.
func smells(body string, present map[string]bool) []Finding {
	var out []Finding
	recipes := recipesOf(body)

	if up, ok := recipes["up"]; ok {
		joined := strings.Join(up, "\n")
		if strings.Contains(joined, "docker compose up") || strings.Contains(joined, "docker-compose up") {
			if !strings.Contains(joined, "--wait") {
				out = append(out, Finding{
					Verb: "up",
					What: "`docker compose up` without --wait",
					Why: "returns as soon as containers are created, not when they serve. " +
						"An agent will probe immediately and conclude the project is broken.",
				})
			}
		}
		if backgrounds(up) && !waitsForReadiness(joined) {
			out = append(out, Finding{
				Verb: "up",
				What: "backgrounds a process without waiting for it",
				Why: "nothing then confirms the project came up, so `up` returns on a project " +
					"that is not yet serving. Backgrounding is fine — poll the health endpoint " +
					"afterwards and fail if it never answers.",
			})
		}
	}

	if logs, ok := recipes["logs"]; ok {
		joined := strings.Join(logs, "\n")
		bounded := strings.Contains(joined, "--tail") || strings.Contains(joined, "--since") ||
			strings.Contains(joined, "tail -n") || strings.Contains(joined, "-n ")
		if !bounded {
			out = append(out, Finding{
				Verb: "logs",
				What: "unbounded",
				Why: "an agent reading these will pull the whole log into its context; " +
					"default to --tail or --since",
			})
		}
		if follows(logs) {
			out = append(out, Finding{
				Verb: "logs",
				What: "follows by default",
				Why:  "blocks forever, and an agent that blocks forever has stopped",
			})
		}
	}

	if down, ok := recipes["down"]; ok {
		joined := strings.Join(down, "\n")
		if strings.Contains(joined, "-v") || strings.Contains(joined, "--volumes") {
			out = append(out, Finding{
				Verb: "down",
				What: "destroys volumes",
				Why: "`down` must preserve data; an agent tidying up should not be able " +
					"to wipe the database. Move this to a separate, explicitly-named target.",
			})
		}
	}
	return out
}

// bgRe matches a shell background operator: a bare `&` that is neither half of
// `&&` nor part of a redirection like `2>&1`. It can sit mid-line —
// `nohup ./server & echo $! > pid` backgrounds just as much as a trailing one.
var bgRe = regexp.MustCompile(`(^|[^&>])&(\s|$)`)

// backgrounds reports whether any recipe line launches something in the
// background.
//
// Checked per line rather than over the joined recipe: an `&&` somewhere else
// in the target is unrelated, and testing the whole text made this answer right
// only by accident.
func backgrounds(lines []string) bool {
	for _, l := range lines {
		if bgRe.MatchString(strings.TrimSuffix(strings.TrimSpace(l), `\`)) {
			return true
		}
	}
	return false
}

// waitsForReadiness reports whether a recipe polls for the thing it started.
//
// Backgrounding is not the sin; returning before the project answers is. A
// target that launches a process and then loops until it responds keeps the
// contract exactly as well as `--wait` does, and flagging it would push people
// towards worse implementations purely to satisfy this checker.
func waitsForReadiness(recipe string) bool {
	for _, marker := range []string{
		"curl", "wget", "--wait", "healthz", "/health", "DEV_HEALTH",
		"pg_isready", "wait-for", "nc -z", "until ",
	} {
		if strings.Contains(recipe, marker) {
			return true
		}
	}
	return false
}

var followRe = regexp.MustCompile(`(^|\s)(-f|--follow)(\s|$)`)

// follows reports whether a logs recipe tails forever.
//
// `-f` is ambiguous in a Makefile: `test -f` and `[ -f` are file-existence
// checks, and matching those flagged a target whose tail was already bounded.
// Only the parts of a line that are not a file test are considered.
func follows(lines []string) bool {
	for _, l := range lines {
		trimmed := strings.TrimPrefix(strings.TrimSpace(l), "@")
		for _, part := range strings.Split(trimmed, "&&") {
			part = strings.TrimSpace(part)
			if strings.HasPrefix(part, "test ") || strings.HasPrefix(part, "[ ") {
				continue
			}
			if followRe.MatchString(part) {
				return true
			}
		}
	}
	return false
}

// commentRe matches a make recipe comment: `@# ...` or `# ...` after the tab.
//
// These have to be stripped before any smell check runs. A `down` target whose
// comment explains *why it does not pass -v* was reported as destroying volumes
// — the checker read the explanation as the command. A checker that punishes
// documentation is a checker that gets documentation deleted.
var commentRe = regexp.MustCompile(`^@?#.*$`)

// recipesOf maps each target to its recipe lines, comments removed.
func recipesOf(body string) map[string][]string {
	out := map[string][]string{}
	var current string
	for _, line := range strings.Split(body, "\n") {
		if strings.HasPrefix(line, "\t") {
			if current != "" {
				trimmed := strings.TrimSpace(line)
				if commentRe.MatchString(trimmed) {
					continue
				}
				out[current] = append(out[current], trimmed)
			}
			continue
		}
		if m := targetRe.FindStringSubmatch(line); m != nil {
			current = m[1]
			continue
		}
		if strings.TrimSpace(line) == "" {
			current = ""
		}
	}
	return out
}

// BehaviourResult is what actually happened when the contract was exercised.
type BehaviourResult struct {
	Verb     string        `json:"verb"`
	OK       bool          `json:"ok"`
	Took     time.Duration `json:"took"`
	Detail   string        `json:"detail,omitempty"`
	Exercise string        `json:"exercise"`
}

// CheckBehaviour runs the contract rather than reading it: up, then status and
// url, then down. This is the only way to learn the thing that matters most —
// whether `up` really did block until the project was usable.
//
// It starts and stops real services, so it is never run implicitly. `houseparty
// dev check --run` asks for it explicitly.
func CheckBehaviour(dir string, timeout time.Duration) ([]BehaviourResult, error) {
	var out []BehaviourResult

	run := func(verb string, exercise string, args ...string) BehaviourResult {
		start := time.Now()
		cmd := exec.Command("make", args...)
		cmd.Dir = dir
		combined, err := cmd.CombinedOutput()
		res := BehaviourResult{Verb: verb, OK: err == nil, Took: time.Since(start), Exercise: exercise}
		if err != nil {
			res.Detail = strings.TrimSpace(lastLines(string(combined), 5))
		}
		return res
	}

	up := run("up", "starts and blocks until usable", "up")
	out = append(out, up)
	if !up.OK {
		return out, nil
	}

	// The claim `up` makes is that the project is usable when it returns. The
	// only honest way to test that is to ask immediately, with no grace period —
	// a sleep here would be the checker papering over exactly the bug it exists
	// to find.
	out = append(out, run("status", "reports healthy immediately after up, with no grace period", "status"))
	out = append(out, run("url", "prints where it landed", "url"))

	// Running up twice must be a no-op rather than a second copy or an error.
	out = append(out, run("up", "idempotent: a second up is harmless", "up"))

	out = append(out, run("down", "stops cleanly", "down"))
	out = append(out, run("down", "idempotent: down with nothing running still succeeds", "down"))
	return out, nil
}

func lastLines(s string, n int) string {
	lines := strings.Split(strings.TrimRight(s, "\n"), "\n")
	if len(lines) > n {
		lines = lines[len(lines)-n:]
	}
	return strings.Join(lines, "\n")
}

// Explain renders the contract itself, for `houseparty dev contract`.
func Explain() string {
	var b strings.Builder
	b.WriteString("The local development contract\n\n")
	b.WriteString("Every repository answers these, whatever is underneath.\n\n")
	for _, v := range Verbs {
		req := "optional"
		if v.Required {
			req = "required"
		}
		fmt.Fprintf(&b, "make %-8s %s  (%s)\n", v.Name, v.Summary, req)
		for _, c := range v.Contract {
			fmt.Fprintf(&b, "             · %s\n", wrap(c, 74, "               "))
		}
		b.WriteString("\n")
	}
	return b.String()
}

func wrap(s string, width int, indent string) string {
	var b strings.Builder
	col := 0
	for i, word := range strings.Fields(s) {
		if col+len(word)+1 > width && i > 0 {
			b.WriteString("\n" + indent)
			col = 0
		} else if i > 0 {
			b.WriteString(" ")
			col++
		}
		b.WriteString(word)
		col += len(word)
	}
	return b.String()
}
