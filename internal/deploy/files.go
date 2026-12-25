package deploy

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/shellquote"
)

// Archive is what a files deploy ships: the tip of origin/<Branch> in a local
// clone, or the pinned commit, limited to Paths. Fetch fills Rev and Tar.
type Archive struct {
	Checkout string
	Branch   string
	Paths    []string
	Dest     string // where it unpacks on the box
	// Pin, when set, is the commit to ship instead of the branch tip: the
	// service's source.revision, or a rollback to what ran before.
	Pin string
	// OnBranch refuses a Pin that is not on origin/<Branch>.
	OnBranch bool
	Rev      string
	Tar      []byte
}

// Git runs git with args in dir and returns its stdout.
type Git func(dir string, args ...string) ([]byte, error)

// Ref is the remote-tracking ref the archive is taken from.
func (a *Archive) Ref() string { return "origin/" + a.Branch }

// Shipping names what the archive ships: the pinned commit, or the branch.
func (a *Archive) Shipping() string {
	if a.Pin != "" {
		return a.Pin[:min(12, len(a.Pin))] + " from " + a.Ref()
	}
	return a.Ref()
}

// Fetch updates the clone's view of origin and archives the branch tip, with
// the commit added as REVISION. The working tree is never read, so local edits
// and the checked-out branch do not matter. It needs git 2.40 or later.
//
// With Pin set it archives that commit, fetching only when the clone does not
// have it yet. With OnBranch also set it always fetches, and refuses a Pin
// that origin/<Branch> does not contain.
func (a *Archive) Fetch(git Git) error {
	if a.Pin != "" && a.OnBranch {
		if _, err := git(a.Checkout, "fetch", "--quiet", "origin", a.Branch); err != nil {
			return fmt.Errorf("git fetch origin %s in %s: %w", a.Branch, a.Checkout, err)
		}
		if _, err := git(a.Checkout, "merge-base", "--is-ancestor", a.Pin, "refs/remotes/"+a.Ref()); err != nil {
			return fmt.Errorf("source.revision %s is not on %s in %s", a.Pin, a.Ref(), a.Checkout)
		}
		a.Rev = a.Pin
	} else if a.Pin != "" {
		if _, err := git(a.Checkout, "cat-file", "-e", a.Pin+"^{commit}"); err != nil {
			if _, err := git(a.Checkout, "fetch", "--quiet", "origin", a.Branch); err != nil {
				return fmt.Errorf("git fetch origin %s in %s: %w", a.Branch, a.Checkout, err)
			}
			if _, err := git(a.Checkout, "cat-file", "-e", a.Pin+"^{commit}"); err != nil {
				return fmt.Errorf("commit %s is not in %s: %w", a.Pin, a.Checkout, err)
			}
		}
		a.Rev = a.Pin
	} else {
		if _, err := git(a.Checkout, "fetch", "--quiet", "origin", a.Branch); err != nil {
			return fmt.Errorf("git fetch origin %s in %s: %w", a.Branch, a.Checkout, err)
		}
		out, err := git(a.Checkout, "rev-parse", "--verify", "refs/remotes/"+a.Ref()+"^{commit}")
		if err != nil {
			return fmt.Errorf("%s in %s: %w", a.Ref(), a.Checkout, err)
		}
		a.Rev = strings.TrimSpace(string(out))
	}
	var err error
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
	checkout := d.Checkout
	if rest, ok := strings.CutPrefix(checkout, "~/"); ok {
		home, err := os.UserHomeDir()
		if err != nil {
			return nil, fmt.Errorf("service %q: deploy.checkout %q: %w", svc.Name, checkout, err)
		}
		checkout = filepath.Join(home, rest)
	}
	branch := "main"
	if svc.Source != nil && svc.Source.Branch != "" {
		branch = svc.Source.Branch
	}
	archive := &Archive{
		Checkout: checkout,
		Branch:   branch,
		Paths:    d.Paths,
		Dest:     d.Path,
	}
	if svc.Source != nil && svc.Source.Revision != "" {
		archive.Pin = svc.Source.Revision
		archive.OnBranch = true
	}
	who := "the ssh user"
	if d.RunAs != "" {
		who = d.RunAs
	}
	note := fmt.Sprintf("unpack %s into %s on %s as %s", archive.Shipping(), d.Path, svc.Host, who)
	if len(d.Prune) > 0 {
		note = fmt.Sprintf("delete %s in %s, then %s", strings.Join(d.Prune, " "), d.Path, note)
	}
	if hasAppEnv(svc) {
		note += ", write " + AppEnvFile
	}
	if d.After != "" {
		note += ", then run: " + d.After
	}
	return &Plan{
		Argv:        []string{"sh", "-c", filesCommand(d.Path, d.RunAs, d.After, d.Prune, hasAppEnv(svc))},
		Remote:      svc,
		Note:        note,
		AppEnv:      svc.Secrets,
		AppEnvPlain: svc.Env,
		Archive:     archive,
	}, nil
}

// KeepArchiveEnv names the variable a files deploy's shell reads for where to
// keep the archive it unpacks.
const KeepArchiveEnv = "HOUSEPARTY_KEEP_ARCHIVE"

// filesCommand reads app.env, when the service has secrets, and then the tar,
// which carries REVISION. The tar is the last frame because only GNU head
// reads exactly n bytes from a pipe; BSD and uutils head read ahead and would
// eat whatever followed it. app.env is small, so dd bs=1 reads it exactly.
// Both go to temp files first, so a short stream changes nothing on the box.
// Then, as runAs: delete the prune paths, unpack into dest over what is
// there, move app.env into dest (0600) and run after in dest.
//
// With KeepArchiveEnv set, the tar is also kept at that path on the box, for
// RestoreOnBox. A failure to keep it does not fail the deploy.
func filesCommand(dest, runAs, after string, prune []string, appEnv bool) string {
	as := ""
	if runAs != "" {
		as = "sudo -n -u " + shellquote.Quote(runAs) + " -H "
	}
	var cmd strings.Builder
	fmt.Fprintf(&cmd, "keep=${%s:-}; unset %s; tmp=; env=; ", KeepArchiveEnv, KeepArchiveEnv)
	if appEnv {
		fmt.Fprintf(&cmd,
			"read -r n && env=$(mktemp \"${TMPDIR:-/tmp}/houseparty.XXXXXX\") && "+
				"dd bs=1 count=\"$n\" of=\"$env\" 2>/dev/null && [ $(wc -c <\"$env\") -eq \"$n\" ] || "+
				"{ rm -f \"$env\"; echo %s >&2; exit 1; }; ",
			shellquote.Quote("deploy aborted: could not receive "+AppEnvFile))
	}
	unpack := `mkdir -p "$1" && cd "$1" && `
	if len(prune) > 0 {
		quoted := make([]string, len(prune))
		for i, p := range prune {
			quoted[i] = shellquote.Quote(p)
		}
		unpack += "rm -rf -- " + strings.Join(quoted, " ") + " && "
	}
	unpack += "tar -x --no-same-owner -f -"
	fmt.Fprintf(&cmd,
		"read -r n && tmp=$(mktemp \"${TMPDIR:-/tmp}/houseparty.XXXXXX\") && "+
			"head -c \"$n\" >\"$tmp\" && [ $(wc -c <\"$tmp\") -eq \"$n\" ] && "+
			"{ [ -z \"$keep\" ] || (umask 077; mkdir -p \"${keep%%/*}\" && cp \"$tmp\" \"$keep.part\" && mv -f \"$keep.part\" \"$keep\") || "+
			"echo 'warning: could not keep the archive on the box; restore-service cannot use it' >&2; } && "+
			"%ssh -c %s sh %s <\"$tmp\" || { rm -f \"$tmp\" ${env:+\"$env\"}; echo %s >&2; exit 1; }; "+
			"rm -f \"$tmp\"; ",
		as, shellquote.Quote(unpack), shellquote.Quote(dest),
		shellquote.Quote("deploy aborted: could not unpack into "+dest))
	if appEnv {
		install := `t=$(mktemp "$1/.` + AppEnvFile + `.XXXXXX") && cat >"$t" && chmod 0600 "$t" && mv -f "$t" "$1/` + AppEnvFile + `"`
		fmt.Fprintf(&cmd,
			"%ssh -c %s sh %s <\"$env\" || { rm -f \"$env\"; echo %s >&2; exit 1; }; rm -f \"$env\"; ",
			as, shellquote.Quote(install), shellquote.Quote(dest),
			shellquote.Quote("deploy failed: the files are in place but "+appEnvPath(dest)+" could not be written"))
	}
	if after != "" {
		fmt.Fprintf(&cmd, "%ssh -lc %s || { echo %s >&2; exit 1; }",
			as, shellquote.Quote("cd "+shellquote.Quote(dest)+" && "+after),
			shellquote.Quote("deploy failed: the files are in place but this failed: "+after))
	}
	return cmd.String()
}
