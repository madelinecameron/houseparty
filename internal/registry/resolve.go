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
// component may be an exact name or an unambiguous abbreviation.
// Exact matches always win.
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

// ResolveExact looks up a project, environment, and optional service by their
// full names. Callers preparing an action must also reject registry load errors.
func (r *Registry) ResolveExact(project, env, service string) (*Match, error) {
	if strings.TrimSpace(project) == "" || strings.TrimSpace(env) == "" {
		return nil, fmt.Errorf("project and environment names are required")
	}
	var match *Env
	for _, candidate := range r.Envs {
		if candidate.Project != project || candidate.Env != env {
			continue
		}
		if match != nil {
			return nil, fmt.Errorf("environment %q is defined more than once", match.Key())
		}
		match = candidate
	}
	if match == nil {
		return nil, fmt.Errorf("no exact match for environment %q", project+"/"+env)
	}

	m := &Match{Env: match}
	if service == "" {
		return m, nil
	}
	m.Service = match.Find(service)
	if m.Service == nil {
		return nil, fmt.Errorf("no exact match for service %q in %s", service, match.Key())
	}
	return m, nil
}

// ActionTarget resolves one active service by its full name.
func (r *Registry) ActionTarget(project, env, service string) (*Match, error) {
	if strings.TrimSpace(service) == "" {
		return nil, fmt.Errorf("service name is required")
	}
	m, err := r.ResolveExact(project, env, service)
	if err != nil {
		return nil, err
	}
	if err := r.checkActionTarget(m.Env, m.Service); err != nil {
		return nil, err
	}
	return m, nil
}

// JoinTarget selects the named service or the environment's unique primary.
func (r *Registry) JoinTarget(project, env string, service *string) (*Match, error) {
	if service != nil {
		return r.ActionTarget(project, env, *service)
	}
	m, err := r.ResolveExact(project, env, "")
	if err != nil {
		return nil, err
	}
	m.Service = m.Env.Primary()
	if m.Service == nil {
		return nil, fmt.Errorf("%s has no joinable service", m.Env.Key())
	}
	rank := primaryRank(m.Service)
	for _, candidate := range m.Env.Services {
		if candidate != m.Service && primaryRank(candidate) == rank {
			return nil, fmt.Errorf("%s has more than one primary service. Specify a service name", m.Env.Key())
		}
	}
	if err := r.checkActionTarget(m.Env, m.Service); err != nil {
		return nil, err
	}
	return m, nil
}

// DeployTargets selects one service or every service declaring a deploy
// configuration. Eligibility is checked for the whole selection.
func (r *Registry) DeployTargets(project, env, service string, all bool) (*Env, []*Service, error) {
	if !all {
		m, err := r.ActionTarget(project, env, service)
		if err != nil {
			return nil, nil, err
		}
		if m.Service.Deploy == nil {
			return nil, nil, fmt.Errorf("%s/%s has no deploy config", m.Env.Key(), m.Service.Name)
		}
		return m.Env, []*Service{m.Service}, nil
	}
	if service != "" {
		return nil, nil, fmt.Errorf("bulk deployment cannot be combined with a service name")
	}
	m, err := r.ResolveExact(project, env, "")
	if err != nil {
		return nil, nil, err
	}
	var targets []*Service
	for _, svc := range m.Env.Services {
		if svc.Deploy == nil {
			continue
		}
		if err := r.checkActionTarget(m.Env, svc); err != nil {
			return nil, nil, err
		}
		targets = append(targets, svc)
	}
	if len(targets) == 0 {
		return nil, nil, fmt.Errorf("%s has no services with a deploy config", m.Env.Key())
	}
	return m.Env, targets, nil
}

func (r *Registry) checkActionTarget(env *Env, svc *Service) error {
	if status := svc.StatusOrDefault(); status != StatusActive {
		return fmt.Errorf("%s/%s is %s", env.Key(), svc.Name, status)
	}
	if machine := r.Machine(svc.Machine); machine != nil && machine.StatusOrDefault() != StatusActive {
		return fmt.Errorf("%s/%s is on machine %s, which is %s", env.Key(), svc.Name, machine.Name, machine.StatusOrDefault())
	}
	return nil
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
	// Match a subsequence only when exactly one candidate matches.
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
