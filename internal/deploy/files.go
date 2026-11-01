package deploy

import (
	"fmt"
	"strings"

	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/shellquote"
)

// Archive is what a files deploy ships: the tip of origin/<Branch> in a local
// clone, limited to Paths. Fetch fills Rev and Tar.
type Archive struct {
	Checkout string
	Branch   string
	Paths    []string
	Rev      string
	Tar      []byte
}

// Git runs git with args in dir and returns its stdout.
type Git func(dir string, args ...string) ([]byte, error)

// Ref is the remote-tracking ref the archive is taken from.
func (a *Archive) Ref() string { return "origin/" + a.Branch }

// Fetch updates the clone's view of origin and archives the branch tip, with
// the commit added as REVISION. The working tree is never read, so local edits
// and the checked-out branch do not matter. It needs git 2.40 or later.
func (a *Archive) Fetch(git Git) error {
	if _, err := git(a.Checkout, "fetch", "--quiet", "origin", a.Branch); err != nil {
		return fmt.Errorf("git fetch origin %s in %s: %w", a.Branch, a.Checkout, err)
	}
	out, err := git(a.Checkout, "rev-parse", "--verify", "refs/remotes/"+a.Ref()+"^{commit}")
	if err != nil {
		return fmt.Errorf("%s in %s: %w", a.Ref(), a.Checkout, err)
	}
	a.Rev = strings.TrimSpace(string(out))
	args := append([]string{"archive", "--format=tar", "--add-virtual-file=REVISION:" + a.Rev + "\n", a.Rev, "--"}, a.Paths...)
	if a.Tar, err = git(a.Checkout, args...); err != nil {
		return fmt.Errorf("git archive %s in %s: %w", a.Rev, a.Checkout, err)
	}
	return nil
}

func buildFiles(svc *registry.Service) (*Plan, error) {
	d := svc.Deploy
	if d.Checkout == "" || d.Path == "" {
		return nil, fmt.Errorf("service %q: deploy method 'files' needs checkout and path", svc.Name)
	}
	branch := "main"
	if svc.Source != nil && svc.Source.Branch != "" {
		branch = svc.Source.Branch
	}
	who := "the ssh user"
	if d.RunAs != "" {
		who = d.RunAs
	}
	note := fmt.Sprintf("unpack origin/%s into %s on %s as %s", branch, d.Path, svc.Host, who)
	if d.After != "" {
		note += ", then run: " + d.After
	}
	return &Plan{
		Argv:   []string{"sh", "-c", filesCommand(d.Path, d.RunAs, d.After)},
		Remote: svc,
		Note:   note,
		Archive: &Archive{
			Checkout: d.Checkout,
			Branch:   branch,
			Paths:    d.Paths,
		},
	}, nil
}

// filesCommand reads one frame, a tar that carries REVISION, unpacks it into
// dest over what is there, then runs after in dest. The tar goes to a temp
// file first, so a short stream changes nothing. Files removed from the repo
// stay on the box. It is a single frame because only GNU head reads exactly
// n bytes from a pipe; BSD and uutils head read ahead and would eat the next.
func filesCommand(dest, runAs, after string) string {
	as := ""
	if runAs != "" {
		as = "sudo -n -u " + shellquote.Quote(runAs) + " -H "
	}
	unpack := `mkdir -p "$1" && tar -x --no-same-owner -C "$1"`
	cmd := fmt.Sprintf(
		"tmp=; read -r n && tmp=$(mktemp \"${TMPDIR:-/tmp}/houseparty.XXXXXX\") && "+
			"head -c \"$n\" >\"$tmp\" && [ $(wc -c <\"$tmp\") -eq \"$n\" ] && "+
			"%ssh -c %s sh %s <\"$tmp\" || { rm -f \"$tmp\"; echo %s >&2; exit 1; }; "+
			"rm -f \"$tmp\"; ",
		as, shellquote.Quote(unpack), shellquote.Quote(dest),
		shellquote.Quote("deploy aborted: could not unpack into "+dest))
	if after != "" {
		cmd += fmt.Sprintf("%ssh -lc %s || { echo %s >&2; exit 1; }",
			as, shellquote.Quote("cd "+shellquote.Quote(dest)+" && "+after),
			shellquote.Quote("deploy failed: the files are in place but this failed: "+after))
	}
	return cmd
}
