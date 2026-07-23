package registry

import (
	"fmt"
	"sort"
	"strings"
)

// Match is a resolved lookup result.
type Match struct {
	Env     *Env
	Service *Service // nil when the query addressed the whole env
}

// AmbiguousError is returned when a query prefix matches more than one thing.
type AmbiguousError struct {
	Query      string
	Candidates []string
}

func (e *AmbiguousError) Error() string {
	return fmt.Sprintf("%q is ambiguous — did you mean: %s", e.Query, strings.Join(e.Candidates, ", "))
}

// NotFoundError is returned when nothing matches, with near-miss suggestions.
type NotFoundError struct {
	Query      string
	DidYouMean []string
}

func (e *NotFoundError) Error() string {
	msg := fmt.Sprintf("no match for %q", e.Query)
	if len(e.DidYouMean) > 0 {
		msg += " — did you mean: " + strings.Join(e.DidYouMean, ", ")
	}
	return msg
}

// Resolve turns positional args (project, env, [service]) into a Match. Each
// component may be an exact name or an unambiguous prefix, so
// `houseparty find dd pr` can resolve acme/prod. Exact matches always win
// over prefix matches.
func (r *Registry) Resolve(project, env, service string) (*Match, error) {
	proj, err := pick(project, r.Projects())
	if err != nil {
		return nil, err
	}

	envs := r.EnvsOf(proj)
	names := make([]string, len(envs))
	byName := map[string]*Env{}
	for i, e := range envs {
		names[i] = e.Env
		byName[e.Env] = e
	}
	envName, err := pick(env, names)
	if err != nil {
		return nil, err
	}
	m := &Match{Env: byName[envName]}

	if service == "" {
		return m, nil
	}
	svcNames := make([]string, len(m.Env.Services))
	for i, s := range m.Env.Services {
		svcNames[i] = s.Name
	}
	svcName, err := pick(service, svcNames)
	if err != nil {
		return nil, err
	}
	m.Service = m.Env.Find(svcName)
	return m, nil
}

// pick resolves q against candidates: exact match first, then unique prefix,
// then unique substring. Ambiguity and misses are reported with suggestions.
func pick(q string, candidates []string) (string, error) {
	for _, c := range candidates {
		if c == q {
			return c, nil
		}
	}
	var prefix, substr []string
	lq := strings.ToLower(q)
	for _, c := range candidates {
		lc := strings.ToLower(c)
		switch {
		case strings.HasPrefix(lc, lq):
			prefix = append(prefix, c)
		case strings.Contains(lc, lq):
			substr = append(substr, c)
		}
	}
	if len(prefix) == 1 {
		return prefix[0], nil
	}
	if len(prefix) > 1 {
		sort.Strings(prefix)
		return "", &AmbiguousError{Query: q, Candidates: prefix}
	}
	if len(substr) == 1 {
		return substr[0], nil
	}
	if len(substr) > 1 {
		sort.Strings(substr)
		return "", &AmbiguousError{Query: q, Candidates: substr}
	}
	// Final tier: subsequence match, so an initialism like "dd" resolves
	// "acme". Only accepted when exactly one candidate matches.
	var subseq []string
	for _, c := range candidates {
		if isSubsequence(lq, strings.ToLower(c)) {
			subseq = append(subseq, c)
		}
	}
	if len(subseq) == 1 {
		return subseq[0], nil
	}
	if len(subseq) > 1 {
		sort.Strings(subseq)
		return "", &AmbiguousError{Query: q, Candidates: subseq}
	}
	return "", &NotFoundError{Query: q, DidYouMean: nearest(q, candidates, 3)}
}

// isSubsequence reports whether all runes of q appear in s in order.
func isSubsequence(q, s string) bool {
	if q == "" {
		return false
	}
	i := 0
	qr := []rune(q)
	for _, r := range s {
		if r == qr[i] {
			if i++; i == len(qr) {
				return true
			}
		}
	}
	return false
}

// nearest returns up to n candidates within a small edit distance of q.
func nearest(q string, candidates []string, n int) []string {
	type scored struct {
		name string
		d    int
	}
	var xs []scored
	for _, c := range candidates {
		d := levenshtein(strings.ToLower(q), strings.ToLower(c))
		if d <= 3 {
			xs = append(xs, scored{c, d})
		}
	}
	sort.Slice(xs, func(i, j int) bool {
		if xs[i].d != xs[j].d {
			return xs[i].d < xs[j].d
		}
		return xs[i].name < xs[j].name
	})
	var out []string
	for i, x := range xs {
		if i >= n {
			break
		}
		out = append(out, x.name)
	}
	return out
}

func levenshtein(a, b string) int {
	ra, rb := []rune(a), []rune(b)
	prev := make([]int, len(rb)+1)
	for j := range prev {
		prev[j] = j
	}
	for i := 1; i <= len(ra); i++ {
		cur := make([]int, len(rb)+1)
		cur[0] = i
		for j := 1; j <= len(rb); j++ {
			cost := 1
			if ra[i-1] == rb[j-1] {
				cost = 0
			}
			cur[j] = min3(prev[j]+1, cur[j-1]+1, prev[j-1]+cost)
		}
		prev = cur
	}
	return prev[len(rb)]
}

func min3(a, b, c int) int {
	if b < a {
		a = b
	}
	if c < a {
		a = c
	}
	return a
}
