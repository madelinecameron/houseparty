// Package provenance answers "what code is actually running in prod?" by
// comparing the revision a service is running against its repository's latest
// commit. Like connect and deploy, planning is separated from execution: this
// package builds the plan for reading a revision and classifies the result, but
// never runs a process or makes a request — the CLI does the I/O. That keeps
// the logic unit-testable and lets --dry-run show exactly how each revision
// would be read.
//
// This is Tier 1: houseparty alone, comparing the deployed SHA to the repo tip
// (in-sync vs drifted). Exact ahead/behind counts and at-risk uncommitted work
// need the commit graph and poppy's fleet state — that is Tier 2, and arrives
// once the shared module lands.
package provenance

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/shellquote"
)

// Drift classifies a deployed revision against the repository tip.
type Drift string

const (
	DriftInSync   Drift = "in-sync"   // deployed SHA matches the branch tip, or the pin
	DriftDrifted  Drift = "drifted"   // deployed SHA differs from the tip, or the pin
	DriftUnknown  Drift = "unknown"   // a revision could not be read
	DriftNoSource Drift = "no-source" // the service declares no readable source
)

// Result is one service's provenance, ready for table or JSON rendering.
type Result struct {
	Ref      string `json:"ref"`
	Repo     string `json:"repo,omitempty"`
	Branch   string `json:"branch,omitempty"`
	Method   string `json:"method,omitempty"`
	Deployed string `json:"deployed,omitempty"` // running SHA (short), "" if unread
	RepoTip  string `json:"repo_tip,omitempty"` // branch tip SHA (short), "" if unread
	Pinned   string `json:"pinned,omitempty"`   // source.revision (short), compared instead of the tip
	Drift    Drift  `json:"drift"`
	Note     string `json:"note,omitempty"` // error or extra context (e.g. why unknown)

	// WIP is the Tier 2 enrichment from poppy: at-risk source work for this
	// service's repository across the fleet. Nil when poppy was not consulted or
	// has no checkout of the repo; the concrete type is poppybridge.WIP, kept as
	// any so this package stays free of the bridge dependency.
	WIP any `json:"wip,omitempty"`
}

// Short abbreviates a full SHA to 12 chars for display, leaving short SHAs and
// non-SHA values untouched.
func Short(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}

// Read describes how to read a service's deployed revision. Exactly one of
// RemoteCmd (run on the box over the service's connect method) or RenderID
// (queried via the Render API) is set.
type Read struct {
	Method    string   // registry.RevisionFrom*
	RemoteCmd []string // command to run on the box; nil for render-api
	RenderID  string   // render service id; empty for box readers
	Note      string   // human description of how the revision is read
}

// Branch returns the branch a source tracks, defaulting to "main".
func Branch(src *registry.Source) string {
	if src != nil && src.Branch != "" {
		return src.Branch
	}
	return "main"
}

// PlanRead returns how to read the deployed revision for a service, or nil when
// the service declares no source to read from (the caller reports no-source).
// A compose service with a source repo and one target service needs no
// revision_from: its container's image is read as for image-label. Nor does
// a files deploy, which always writes REVISION into deploy.path.
func PlanRead(svc *registry.Service) (*Read, error) {
	src := svc.Source
	if src == nil {
		return nil, nil
	}
	method := src.RevisionFrom
	if method == "" {
		switch {
		case src.Repo == "" || !svc.Shellable():
			return nil, nil
		case composeService(svc) != "":
			method = registry.RevisionFromImageLabel
		case svc.Deploy != nil && svc.Deploy.Method == "files" && svc.Deploy.Path != "":
			method = registry.RevisionFromFile
		default:
			return nil, nil
		}
	}
	switch method {
	case registry.RevisionFromFile:
		path := src.RevisionPath
		if path == "" {
			dir := deployPath(svc)
			if dir == "" {
				return nil, fmt.Errorf("service %q: revision_from=file needs source.revision_path or deploy.path", svc.Name)
			}
			path = strings.TrimRight(dir, "/") + "/REVISION"
		}
		cmd := []string{"cat", path}
		if svc.Deploy != nil && svc.Deploy.RunAs != "" {
			cmd = append([]string{"sudo", "-n", "-u", svc.Deploy.RunAs}, cmd...)
		}
		return &Read{
			Method:    method,
			RemoteCmd: cmd,
			Note:      fmt.Sprintf("cat %s on %s", path, svc.Host),
		}, nil

	case registry.RevisionFromImageLabel:
		inspect := "docker inspect --format " + shellquote.Quote(imageFormat)
		if src.Container == "" && composeService(svc) != "" {
			service := composeService(svc)
			return &Read{
				Method: method,
				RemoteCmd: []string{"sh", "-c", fmt.Sprintf(`cd %s && id=$(docker compose ps -q %s | head -n 1) && [ -n "$id" ] && %s "$id"`,
					shellquote.Quote(svc.Deploy.Path), shellquote.Quote(service), inspect)},
				Note: fmt.Sprintf("image revision of compose service %s in %s on %s", service, svc.Deploy.Path, svc.Host),
			}, nil
		}
		container := src.Container
		if container == "" {
			container = svc.Name
		}
		return &Read{
			Method:    method,
			RemoteCmd: []string{"sh", "-c", inspect + " " + shellquote.Quote(container)},
			Note:      fmt.Sprintf("image revision of %s on %s", container, svc.Host),
		}, nil

	case registry.RevisionFromRenderAPI:
		id := svc.ProviderID
		if id == "" && svc.Deploy != nil {
			id = svc.Deploy.Service
		}
		if id == "" {
			return nil, fmt.Errorf("service %q: revision_from=render-api needs provider_id or deploy.service", svc.Name)
		}
		return &Read{
			Method:   src.RevisionFrom,
			RenderID: id,
			Note:     fmt.Sprintf("latest Render deploy commit for %s", id),
		}, nil

	default:
		return nil, fmt.Errorf("service %q: unknown revision_from %q", svc.Name, method)
	}
}

// imageFormat prints a container's OCI revision label, then its image ref.
const imageFormat = `{{ index .Config.Labels "org.opencontainers.image.revision" }} {{ .Config.Image }}`

// composeService is the one compose service a compose deploy targets, or "".
func composeService(svc *registry.Service) string {
	if d := svc.Deploy; d != nil && d.Method == "compose" && d.Path != "" {
		return d.Service
	}
	return ""
}

// Parse extracts the revision from what the planned read printed.
func (r *Read) Parse(raw string) string {
	if r.Method == registry.RevisionFromImageLabel {
		return ParseImageRevision(raw)
	}
	return ParseRevision(raw)
}

var shaRe = regexp.MustCompile(`^[0-9a-f]{7,40}$`)

// ParseImageRevision takes what imageFormat printed. The revision label wins;
// without one, an image tag that is a commit (abc1234 or sha-abc1234) is used.
// Anything else, such as a :latest tag, is no revision at all.
func ParseImageRevision(raw string) string {
	fields := strings.Fields(strings.ToLower(raw))
	if len(fields) == 0 {
		return ""
	}
	if len(fields) > 1 && shaRe.MatchString(fields[0]) {
		return fields[0]
	}
	ref := fields[len(fields)-1]
	if i := strings.LastIndex(ref, ":"); i >= 0 && !strings.Contains(ref[i:], "/") {
		tag := strings.TrimPrefix(ref[i+1:], "sha-")
		if shaRe.MatchString(tag) {
			return tag
		}
	}
	return ""
}

// Classify compares a deployed revision to a repo tip. Either being empty means
// something could not be read, which is Unknown rather than a false in-sync.
func Classify(deployed, tip string) Drift {
	if deployed == "" || tip == "" {
		return DriftUnknown
	}
	if shaEqual(deployed, tip) {
		return DriftInSync
	}
	return DriftDrifted
}

// ParseRevision extracts a SHA from a reader's raw stdout: trims surrounding
// whitespace and takes the first token, tolerating trailing newlines or a
// "version: <sha>" style prefix from some tools.
func ParseRevision(raw string) string {
	fields := strings.Fields(strings.TrimSpace(raw))
	if len(fields) == 0 {
		return ""
	}
	return fields[len(fields)-1]
}

// ParseLsRemote takes the first SHA from `git ls-remote` output
// ("<sha>\t<ref>" per line).
func ParseLsRemote(raw string) string {
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		return strings.Fields(line)[0]
	}
	return ""
}

// shaEqual reports whether two revisions name the same commit, allowing a short
// SHA to match a long one by prefix (git's own abbreviation rule). Comparison is
// case-insensitive; a common prefix shorter than 7 chars is treated as no match
// to avoid coincidental collisions.
func shaEqual(a, b string) bool {
	a, b = strings.ToLower(strings.TrimSpace(a)), strings.ToLower(strings.TrimSpace(b))
	if a == "" || b == "" {
		return false
	}
	if a == b {
		return true
	}
	short, long := a, b
	if len(short) > len(long) {
		short, long = long, short
	}
	return len(short) >= 7 && strings.HasPrefix(long, short)
}

func deployPath(svc *registry.Service) string {
	if svc.Deploy != nil {
		return svc.Deploy.Path
	}
	return ""
}
