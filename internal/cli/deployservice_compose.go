package cli

import (
	"archive/tar"
	"bytes"
	"errors"
	"fmt"
	"os"
	"path"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/madelinecameron/houseparty/internal/deploy"
	"github.com/madelinecameron/houseparty/internal/leadtime"
	"github.com/madelinecameron/houseparty/internal/provenance"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/shellquote"
)

var (
	fullCommit = regexp.MustCompile(`^[0-9a-f]{40}$`)
	// imageVariable is the variable a compose image is read from, as in
	// ${APP_IMAGE:-} or ${APP_IMAGE:?set in .env}.
	imageVariable = regexp.MustCompile(`^\$\{([A-Za-z_][A-Za-z0-9_]*)`)
)

// composeImageFormat prints a container's image id, its OCI revision label and
// its image ref.
const composeImageFormat = `{{.Image}} {{index .Config.Labels "org.opencontainers.image.revision"}} {{.Config.Image}}`

// composeDeploy is what a compose deploy-service ships and what it replaces,
// beside the commits in deployServicePlan.
type composeDeploy struct {
	replacedImage string // the image id deploy.service ran
	replacedRef   string // the ref its container named
	image         string // the ref of the branch tip's image, pinned in the deploy files
	dests         []string
	healthTries   int
	healthEvery   time.Duration
}

// composeDeployRefusal says what a compose service lacks for deploy-service,
// or "".
func composeDeployRefusal(svc *registry.Service) string {
	d := svc.Deploy
	switch {
	case d.Service == "" || d.Path == "":
		return "names no single compose service in a deploy path"
	case !d.Rollback: // which the registry allows only with a health check
		return "does not set deploy.rollback"
	case d.Migrate != "":
		return "runs deploy.migrate"
	case svc.Restart.Drains():
		return "declares a restart drain"
	case svc.Source == nil || svc.Source.Repo == "":
		return "declares no source.repo"
	}
	return ""
}

// planComposeDeploy reads the action's receipt and what deploy.service runs.
// A replay takes what the receipt names. A new apply or guard refuses unless
// the image runs the expected commit, then reads the branch tip, pins its
// image in the deploy files and stages them on the box.
func (ctx *Context) planComposeDeploy(env *registry.Env, plan *deploy.Plan, p *deployServicePlan, operation string, start time.Time) error {
	svc, d := p.svc, p.svc.Deploy
	running := fmt.Sprintf(`cd %s && id=$(docker compose ps -a -q %s | head -n 1) && [ -n "$id" ] && docker inspect -f %s "$id"`,
		shellquote.Quote(d.Path), shellquote.Quote(d.Service), shellquote.Quote(composeImageFormat))
	out, err := ctx.onBox(svc, []string{"sh", "-c", fmt.Sprintf(`( cat %s ) </dev/null 2>/dev/null; printf '\n--houseparty--\n'; ( %s ) </dev/null 2>/dev/null`,
		p.receipt(), running)})
	if err != nil {
		return fmt.Errorf("read the box before a deploy: %w", err)
	}
	receipt, current, ok := strings.Cut(out, "\n--houseparty--\n")
	if !ok {
		return errors.New("read the box before a deploy: incomplete answer")
	}
	if receipt = strings.TrimSpace(receipt); receipt != "" {
		if err := p.readReceipt(receipt); err != nil {
			return err
		}
		ctx.composeChecks(p.compose, plan)
		return nil
	}
	if operation == "status" || operation == "undo" {
		return nil
	}
	f := strings.Fields(current)
	superseded := &ExitError{Code: exitSuperseded, Err: fmt.Errorf("%s runs %q, not an image of the expected revision %s", p.lock.service, strings.TrimSpace(current), p.expected)}
	if len(f) < 2 {
		return superseded
	}
	image, err := deploy.ParsePrevious(svc, f[0])
	if rev := provenance.ParseImageRevision(strings.Join(f[1:], " ")); err != nil || !sameRevision(rev, p.expected) {
		return superseded
	}
	ref := f[len(f)-1]
	tip, err := readRepoTip(svc.Source.Repo, provenance.Branch(svc.Source))
	if err != nil || !fullCommit.MatchString(tip) {
		return fmt.Errorf("deploy %s: nothing was changed on %s: read the tip of %s: %v", svc.Name, svc.Host, provenance.Branch(svc.Source), err)
	}
	pinned, err := pinnedImage(ref, p.expected, tip)
	if err != nil {
		return &ExitError{Code: exitNotGuarded, Err: fmt.Errorf("%s: %w", p.lock.service, err)}
	}
	archive, err := composeFilesArchive(svc, plan.Files, pinned)
	if err != nil {
		return &ExitError{Code: exitNotGuarded, Err: fmt.Errorf("%s: %w", p.lock.service, err)}
	}
	if err := ctx.stageArchive(svc, p.lock.archive(tip), archive); err != nil {
		return fmt.Errorf("deploy %s: nothing was changed on %s: stage the deploy files: %w", svc.Name, svc.Host, err)
	}
	p.revision = tip
	p.compose = &composeDeploy{replacedImage: image, replacedRef: ref, image: pinned}
	ctx.composeChecks(p.compose, plan)
	p.lock.deployID, p.lock.migrations = deployID(env, svc, start), ctx.composeMigrationsMark(svc, p.expected, tip)
	return nil
}

// composeMigrationsMark is what the marker records about deploy.migrations
// for a deploy from expected to tip: whether GitHub says a file it names
// changed between them, as composeMigrations decides for deploy. It is
// unknown without deploy.migrations, or when GitHub cannot be asked.
func (ctx *Context) composeMigrationsMark(svc *registry.Service, expected, tip string) string {
	m := svc.Deploy.Migrations
	if m == nil || m.None {
		return migrationsUnknown
	}
	if expected == tip {
		return migrationsUnchanged
	}
	repo, ok := leadtime.GitHubRepo(svc.Source.Repo)
	if !ok || ctx.ChangedFiles == nil {
		return migrationsUnknown
	}
	files, err := ctx.ChangedFiles(repo, expected, tip)
	if err != nil {
		return migrationsUnknown
	}
	return migrationsIn(m, files)
}

// composeChecks sets the deploy files a compose deploy keeps and the health
// wait, as deploy waits for a service with deploy.rollback.
func (ctx *Context) composeChecks(c *composeDeploy, plan *deploy.Plan) {
	for _, f := range plan.Files {
		c.dests = append(c.dests, f.Dest)
	}
	c.healthEvery = ctx.healthEvery()
	c.healthTries = max(1, int(ctx.healthWithin()/c.healthEvery))
}

// pinnedImage is ref with the tag of tip in place of the tag of expected, in
// the same form: the full commit, a short one, or sha-<short>.
func pinnedImage(ref, expected, tip string) (string, error) {
	repo, tag := ref, ""
	if i := strings.LastIndex(repo, "@"); i >= 0 {
		repo = repo[:i]
	}
	if i := strings.LastIndex(repo, ":"); i > strings.LastIndex(repo, "/") {
		repo, tag = repo[:i], repo[i+1:]
	}
	short := strings.TrimPrefix(tag, "sha-")
	if len(short) < 7 || len(short) > len(tip) || !strings.HasPrefix(expected, short) {
		return "", fmt.Errorf("the image tag of %s does not name the commit %s", ref, expected)
	}
	return repo + ":" + tag[:len(tag)-len(short)] + tip[:len(short)], nil
}

// composeFilesArchive is a tar of the deploy files, with the variable the
// compose files read deploy.service's image from replaced by image, as the
// CI deploy pins it. The last compose file that sets the image wins, as in
// compose.
func composeFilesArchive(svc *registry.Service, files []deploy.File, image string) ([]byte, error) {
	contents := make([][]byte, len(files))
	variable := ""
	deps, pulls := map[string][]string{}, map[string]string{}
	for i, f := range files {
		b, err := os.ReadFile(f.Local)
		if err != nil {
			return nil, err
		}
		contents[i] = b
		var c struct {
			Services map[string]struct {
				Image      string `yaml:"image"`
				PullPolicy string `yaml:"pull_policy"`
				DependsOn  any    `yaml:"depends_on"`
			} `yaml:"services"`
		}
		if !isYAML(f.Dest) || yaml.Unmarshal(b, &c) != nil {
			continue
		}
		for name, s := range c.Services {
			if name == svc.Deploy.Service && s.Image != "" {
				variable = ""
				if m := imageVariable.FindStringSubmatch(s.Image); m != nil {
					variable = m[1]
				}
			}
			if s.PullPolicy != "" {
				pulls[name] = s.PullPolicy
			}
			deps[name] = append(deps[name], dependencies(s.DependsOn)...)
		}
	}
	if variable == "" {
		return nil, fmt.Errorf("no deploy file sets the image of %s from a variable", svc.Deploy.Service)
	}
	if dep := pullingDependency(svc.Deploy.Service, deps, pulls); dep != "" {
		return nil, fmt.Errorf("%s depends on %s, whose pull_policy %s pulls a new image that an undo would not put back", svc.Deploy.Service, dep, pulls[dep])
	}
	reference := regexp.MustCompile(`\$\{` + variable + `(:?[-?][^}]*)?\}`)
	var buf bytes.Buffer
	tw := tar.NewWriter(&buf)
	for i, f := range files {
		b := contents[i]
		if isYAML(f.Dest) {
			b = reference.ReplaceAllLiteral(b, []byte(image))
		}
		hdr := &tar.Header{Typeflag: tar.TypeReg, Name: f.Dest, Mode: int64(f.Mode.Perm()), Size: int64(len(b)), ModTime: time.Now()}
		if err := tw.WriteHeader(hdr); err != nil {
			return nil, err
		}
		if _, err := tw.Write(b); err != nil {
			return nil, err
		}
	}
	if err := tw.Close(); err != nil {
		return nil, err
	}
	return buf.Bytes(), nil
}

// dependencies are the services a compose depends_on names, as a list or a
// map.
func dependencies(dependsOn any) []string {
	var names []string
	switch d := dependsOn.(type) {
	case []any:
		for _, n := range d {
			if s, ok := n.(string); ok {
				names = append(names, s)
			}
		}
	case map[string]any:
		for n := range d {
			names = append(names, n)
		}
	}
	return names
}

// pullingDependency is a service that `up` of service starts, directly or
// through another, and pulls even when its image is on the box, or "". The
// deploy pulls only service, so any other dependency starts on the image it
// ran before, which the undo starts again.
func pullingDependency(service string, deps map[string][]string, pulls map[string]string) string {
	seen := map[string]bool{service: true}
	queue := slices.Clone(deps[service])
	for len(queue) > 0 {
		dep := queue[0]
		queue = queue[1:]
		if seen[dep] {
			continue
		}
		seen[dep] = true
		switch pulls[dep] {
		case "", "missing", "if_not_present", "never":
		default:
			return dep
		}
		queue = append(queue, deps[dep]...)
	}
	return ""
}

func isYAML(name string) bool {
	ext := path.Ext(name)
	return ext == ".yml" || ext == ".yaml"
}

// composeOpen takes the lock and defines the functions the compose operations
// share. hp_deploy keeps the deploy files it replaces beside the receipt, then
// writes the staged ones and pulls and recreates deploy.service. hp_undo puts
// those files back and starts the replaced image under the ref it ran as.
// Both wait for the health check; an undo whose image fails it ends
// undone_unhealthy.
func (p *deployServicePlan) composeOpen() (string, error) {
	c, d, l := p.compose, p.svc.Deploy, p.lock
	check, err := healthCheck(p.svc.Health, healthKinds(p.svc.Health), 0)
	if err != nil {
		return "", err
	}
	probe, err := deploy.PreviousCommand(p.svc)
	if err != nil {
		return "", err
	}
	marker := `"` + l.markerPath() + `"`
	return l.acquire("-n", true) + p.receiptShell() + fmt.Sprintf(`
	hp_healthy() {
		n=0
		while :; do
			( %[1]s exit 1 ) && return 0
			n=$((n+1)); [ "$n" -lt %[2]d ] || return 1
			sleep %[3]s
		done
	}
	hp_deploy() {
		( cd %[4]s || exit 1
		: >"$receipt.absent" || exit 1
		set --
		for f in %[5]s; do
			if [ -e "$f" ] || [ -L "$f" ]; then set -- "$@" "$f"; else printf '%%s\n' "$f" >>"$receipt.absent" || exit 1; fi
		done
		[ "$#" = 0 ] || tar -cf "$receipt.files" -- "$@" || exit 1
		tar --no-same-owner -xf %[6]s || exit 1
		%[7]s
		) </dev/null >&2 9>&-
	}
	hp_passed() {
		img=$(%[8]s </dev/null 9>&-) && printf '%%s %%s %%s %%s %%s\n' %[9]s "$img" %[10]s %[11]s %[12]s >%[13]s && sync -f %[13]s
	}
	hp_undo() {
		printf 'undoing\n' >>"$receipt" && sync -f "$receipt" || exit %[14]d
		( cd %[4]s || exit 1
		[ ! -f "$receipt.files" ] || tar --no-same-owner -xf "$receipt.files" || exit 1
		[ ! -f "$receipt.absent" ] || while IFS= read -r f; do rm -f -- "$f" || exit 1; done <"$receipt.absent"
		docker tag %[15]s %[16]s && docker compose up -d --pull never %[17]s
		) </dev/null >&2 9>&- || exit %[14]d
		if hp_healthy; then hp_mark undone; else hp_mark undone_unhealthy; fi
	}
	`, check, c.healthTries, strconv.FormatFloat(c.healthEvery.Seconds(), 'f', 3, 64), shellquote.Quote(d.Path), shellquote.Join(c.dests), l.archive(p.revision),
		deploy.ComposeUpCommand(p.svc), shellquote.Join(probe), shellquote.Quote(l.service), shellquote.Quote(l.deployID),
		shellquote.Quote("passed:"+l.restartUnit), shellquote.Quote(l.migrations), marker, exitReceiptUnknown,
		c.replacedImage, shellquote.Quote(c.replacedRef), shellquote.Quote(d.Service)), nil
}

// composeOperation is the shell of a compose apply or undo, to run after
// composeOpen. Apply writes the marker, as a deploy does, and once the health
// check passes records the new image in it as a passed watch would.
func (p *deployServicePlan) composeOperation(name string) (string, error) {
	c, l := p.compose, p.lock
	held := shellquote.Join([]string{"docker", "image", "inspect", c.replacedImage}) + " </dev/null >/dev/null 2>&1 9>&-"
	if name == "undo" {
		return fmt.Sprintf(`hp_last
	case "$last" in
		applied\ *)
			[ "$(cut -d' ' -f3 "%[1]s" 2>/dev/null)" = %[2]s ] || exit %[3]d
			%[4]s || exit %[5]d
			hp_undo;;
		'') exit %[5]d;;
	esac
	printf '%%s\n' "$last"`, l.markerPath(), l.deployID, exitSuperseded, held, exitNotRestorable), nil
	}
	probe, err := deploy.PreviousCommand(p.svc)
	if err != nil {
		return "", err
	}
	return fmt.Sprintf(`hp_last
	if [ -z "$last" ]; then
		[ -f %[1]s ] && %[2]s || exit %[3]d
		[ "$(%[4]s </dev/null 9>&-)" = %[5]s ] || exit %[6]d
		(umask 077; set -C; printf '%%s\n' "$expected" >"$receipt") && sync -f "$receipt" || exit %[7]d
		printf '%%s\n' %[8]s >"%[9]s" && sync -f "%[9]s" || exit %[7]d
		if hp_deploy && hp_healthy; then hp_passed || exit %[7]d; hp_mark applied; else hp_undo; fi
	fi
	printf '%%s\n' "$last"`, l.archive(p.revision), held, exitNotRestorable, shellquote.Join(probe), c.replacedImage,
		exitSuperseded, exitReceiptUnknown, shellquote.Quote(l.markerLine()), l.markerPath()), nil
}
