package cli

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/madelinecameron/houseparty/internal/leadtime"
	"github.com/madelinecameron/houseparty/internal/registry"
	"github.com/madelinecameron/houseparty/internal/shellquote"
	"gopkg.in/yaml.v3"
)

const (
	exitBeforeFailed   = 79
	exitReceiptUnknown = 80
)

var (
	guardedUnit      = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9@._:-]*\.service$`)
	composeService   = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)
	guardedSSHUser   = regexp.MustCompile(`^[a-z_][a-z_0-9-]*$`)
	expectedDeployID = regexp.MustCompile(`^[0-9a-f]{16}$`)
	operatorActionID = regexp.MustCompile(`^operator:[1-9][0-9]{0,18}/[1-9][0-9]{0,18}$`)
)

var cmdRestartService = &Command{
	Name: "restart-service", Args: "<project> <env> <service> <expected-deploy-id> <action-id> [--unhealthy http|tcp|cmd] [--status | --guard --expect-unit <unit>] [--on-box]",
	Short: "Restart one internal service",
	Long: `Restarts the systemd unit or compose service of an internal service.
Requires an exact service and a passed deploy watch. The unit or container must
have failed, or with --unhealthy the named health check must fail on the box.
An unhealthy service with a restart: block is drained first and restarted when
it is ready or restart.wait ends.
--status reads the action receipt without restarting the service.
--guard with --json and --expect-unit opens a lock session for up to five
minutes plus the drain's wait. Send check, apply or status, and release on separate lines.
The session starts with a JSON receipt. Each check and operation returns one
more receipt. Release closes the session.
--on-box runs the box commands here instead of over ssh. It is refused unless
this host's name is the service's machine.
--dry-run prints the planned request without connecting to the box.
Repeating an action ID returns its receipt. An unfinished receipt blocks replay.`,
	Run: runRestartService,
}

// guardedRestart overrides the systemd unit of one service.
type guardedRestart struct {
	Machine string `yaml:"machine"`
	User    string `yaml:"user"`
	Unit    string `yaml:"unit"`
}

// restartPolicy is the part of ops/review-policy.yaml restart-service reads:
// the stage of each repo and the unit overrides.
type restartPolicy struct {
	Repos map[string]struct {
		Stage string `yaml:"stage"`
	} `yaml:"repos"`
	Restarts map[string]guardedRestart `yaml:"guarded_restarts"`
}

func loadRestartPolicy(root string) (*restartPolicy, error) {
	data, err := os.ReadFile(filepath.Join(root, "ops", "review-policy.yaml"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var p restartPolicy
	if err := yaml.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("read restart policy from review policy: %w", err)
	}
	return &p, nil
}

// restartTarget is what restart-service restarts: a systemd unit, or a
// compose service in dir. unit names it in markers and receipts.
type restartTarget struct {
	unit string
	dir  string
}

// neverRestarted are the infra/prod machines no restart may touch: Vault and
// the Proxmox host.
var neverRestarted = []string{"vault", "proxmox"}

// onMachine reports whether svc's host is its machine: the machine's name, or
// the host of the machine's own shell entry.
func onMachine(reg *registry.Registry, svc *registry.Service) bool {
	if svc.Host == svc.Machine {
		return true
	}
	for _, e := range reg.Envs {
		for _, s := range e.Services {
			if s.Role == registry.RoleMachine && s.Machine == svc.Machine && s.Host != "" && s.Host == svc.Host {
				return true
			}
		}
	}
	return false
}

func protectedHost(reg *registry.Registry, svc *registry.Service) bool {
	for _, mr := range reg.Machines() {
		if mr.Env.Project == "infra" && mr.Env.Env == "prod" && slices.Contains(neverRestarted, mr.Machine.Name) &&
			(svc.Machine == mr.Machine.Name || svc.Host == mr.Machine.Name) {
			return true
		}
	}
	return false
}

// target returns what restart-service may restart for svc, or a zero target.
// The service's repo must be at stage internal and its machine of class
// internal. A guarded_restarts entry overrides the unit of a files deploy.
func (p *restartPolicy) target(reg *registry.Registry, env *registry.Env, svc *registry.Service) restartTarget {
	if p == nil || reg == nil || (svc.Restart != nil && svc.Restart.Never) || protectedHost(reg, svc) || svc.Source == nil {
		return restartTarget{}
	}
	repo, ok := leadtime.GitHubRepo(svc.Source.Repo)
	if !ok || p.Repos[repo].Stage != "internal" {
		return restartTarget{}
	}
	m := reg.Machine(svc.Machine)
	if m == nil || m.Class != "internal" || !onMachine(reg, svc) ||
		!guardedSSHUser.MatchString(svc.User) || svc.SSHJump != "" || (svc.SSHPort != 0 && svc.SSHPort != 22) ||
		(svc.Connect != registry.ConnectSSH && svc.Connect != registry.ConnectTailscaleSSH) ||
		svc.StatusOrDefault() != registry.StatusActive || svc.Deploy == nil {
		return restartTarget{}
	}
	ref := registry.Ref{Project: env.Project, Env: env.Env, Service: svc.Name}.String()
	if o, ok := p.Restarts[ref]; ok && (o.Machine != m.Name || o.User != svc.User) {
		return restartTarget{}
	}
	t := p.unitOf(ref, svc)
	if t.unit == "" {
		return t
	}
	for _, e := range reg.Envs {
		for _, other := range e.Services {
			oref := registry.Ref{Project: e.Project, Env: e.Env, Service: other.Name}.String()
			if oref != ref && other.Machine == svc.Machine && p.unitOf(oref, other) == t {
				return restartTarget{}
			}
		}
	}
	return t
}

// unitOf reads the unit from the registry entry: the override or logs.unit
// of a files deploy, or the one compose service a compose deploy names.
func (p *restartPolicy) unitOf(ref string, svc *registry.Service) restartTarget {
	d := svc.Deploy
	switch {
	case d == nil:
		return restartTarget{}
	case d.Method == "compose" && composeService.MatchString(d.Service) && d.Path != "":
		return restartTarget{unit: "compose:" + d.Service, dir: d.Path}
	case d.Method == "files":
		unit := ""
		if p != nil {
			unit = p.Restarts[ref].Unit
		}
		if unit == "" && svc.Logs != nil {
			unit = svc.Logs.Unit
		}
		if guardedUnit.MatchString(unit) {
			return restartTarget{unit: unit}
		}
	}
	return restartTarget{}
}

// unhealthyCheck is a shell snippet that exits exitBeforeFailed unless the
// named health check fails when run on the box.
func unhealthyCheck(h *registry.Health, kind string) (string, error) {
	fail := func(tool string, probe []string) string {
		var b strings.Builder
		if tool != "" {
			fmt.Fprintf(&b, "command -v %s >/dev/null 2>&1 || exit %d; ", tool, exitBeforeFailed)
		}
		fmt.Fprintf(&b, "if %s </dev/null >/dev/null 2>&1 9>&-; then exit %d; fi; ", shellquote.Join(probe), exitBeforeFailed)
		return b.String()
	}
	if h == nil {
		h = &registry.Health{}
	}
	switch {
	case kind == "http" && h.HTTP != "":
		return fail("curl", []string{"curl", "-fsS", "-m", "5", "-o", "/dev/null", "--", h.HTTP}), nil
	case kind == "tcp" && h.TCP != "":
		host, port, err := net.SplitHostPort(h.TCP)
		if err != nil {
			return "", fmt.Errorf("health.tcp %q: %w", h.TCP, err)
		}
		return fail("nc", []string{"nc", "-z", "-w", "5", host, port}), nil
	case kind == "cmd" && h.Cmd != "":
		return fail("", []string{"sh", "-c", h.Cmd}), nil
	}
	return "", fmt.Errorf("the service declares no %s health check", kind)
}

type restartReceipt struct {
	State            string     `json:"state"`
	ActionID         string     `json:"action_id"`
	Service          string     `json:"service"`
	ExpectedDeployID string     `json:"expected_deploy_id"`
	Unit             string     `json:"unit"`
	Unhealthy        string     `json:"unhealthy,omitempty"`
	Drain            string     `json:"drain,omitempty"`
	Revision         string     `json:"revision,omitempty"`
	Replaced         string     `json:"replaced,omitempty"`
	AppliedAt        *time.Time `json:"applied_at,omitempty"`
}

type restartRequest struct {
	status, guard     bool
	onBox             bool
	expect, unhealthy string
}

func parseRestartFlags(flags []string) (restartRequest, error) {
	var r restartRequest
	for i := 0; i < len(flags); i++ {
		switch f := flags[i]; {
		case f == "--status":
			r.status = true
		case f == "--guard":
			r.guard = true
		case f == "--on-box":
			r.onBox = true
		case (f == "--expect-unit" || f == "--unhealthy") && i+1 < len(flags):
			i++
			if f == "--expect-unit" {
				r.expect = flags[i]
			} else {
				r.unhealthy = flags[i]
			}
		default:
			return r, fmt.Errorf("unknown or incomplete flag %q", f)
		}
	}
	if (r.status && (r.guard || r.unhealthy != "")) || r.guard != (r.expect != "") {
		return r, errors.New("use --status alone, and --guard with --expect-unit")
	}
	return r, nil
}

func runRestartService(ctx *Context, args []string) error {
	if len(args) < 5 {
		return errors.New("need <project> <env> <service> <expected-deploy-id> <action-id> [--unhealthy http|tcp|cmd] [--status | --guard --expect-unit <unit>] [--on-box]")
	}
	req, err := parseRestartFlags(args[5:])
	if err != nil {
		return err
	}
	if req.guard && (!ctx.JSON || ctx.DryRun) {
		return errors.New("--guard requires --json and a live connection to the configured service")
	}
	m, lock, err := ctx.guardedService("restart-service", args)
	if err != nil {
		return err
	}
	if req.onBox {
		if err := ctx.useThisBox(m.Service); err != nil {
			return err
		}
	}
	if req.unhealthy != "" {
		if lock.restartCheck, err = unhealthyCheck(m.Service.Health, req.unhealthy); err != nil {
			return fmt.Errorf("%s: %w", lock.service, err)
		}
	}
	// A crashed service has nothing to drain; a running, unhealthy one does,
	// and is restarted when wait ends whatever it still runs.
	if req.unhealthy != "" {
		lock.drain = newDrainStep(m.Env, m.Service, restartTarget{unit: lock.restartUnit, dir: lock.restartDir}, false)
	}
	if req.guard && req.expect != lock.restartUnit {
		return fmt.Errorf("%s expected unit differs from the registry", lock.service)
	}
	r := restartReceipt{State: "planned", ActionID: args[4], Service: lock.service, ExpectedDeployID: lock.deployID, Unit: lock.restartUnit, Unhealthy: req.unhealthy}
	if req.guard {
		return ctx.runRestartGuard(m.Service, lock, r)
	}
	if !ctx.DryRun {
		argv, err := ctx.boxCommand(m.Service, lock.restart(r.ActionID, req.status))
		if err != nil {
			return err
		}
		log := &drainLog{w: ctx.Err}
		out, err := outputTo(argv, log)
		ctx.recordDrain(lock.drain, log)
		r.Drain = log.result
		if err != nil {
			return restartError(err)
		}
		r.State, r.AppliedAt, err = parseRestartReceipt(out, req.status)
		if err != nil {
			return err
		}
	}
	if ctx.JSON {
		return ctx.writeJSON(r)
	}
	fmt.Fprintf(ctx.Out, "%s %s on %s (%s, deploy %s)\n", r.State, r.Unit, r.Service, r.ActionID, r.ExpectedDeployID)
	return nil
}

// useThisBox makes the box commands run here instead of over ssh, and refuses
// on a host that is not the service's machine.
func (ctx *Context) useThisBox(svc *registry.Service) error {
	here, err := os.Hostname()
	if err != nil {
		return err
	}
	if here != svc.Machine {
		return fmt.Errorf("--on-box: this host is %s, but %s runs on %s", here, svc.Name, svc.Machine)
	}
	ctx.onBoxHost = true
	return nil
}

// guardedService resolves the exact service, deploy ID and action ID that
// start args, and refuses a service outside restartPolicy.target.
func (ctx *Context) guardedService(command string, args []string) (*registry.Match, *boxLock, error) {
	if args[2] == "" || !expectedDeployID.MatchString(args[3]) || !operatorActionID.MatchString(args[4]) {
		return nil, nil, errors.New("need an exact service, a 16-digit deploy ID and an Operator action ID")
	}
	reg, err := ctx.Registry()
	if err != nil {
		return nil, nil, err
	}
	m, err := reg.Resolve(args[0], args[1], args[2])
	if err != nil {
		return nil, nil, err
	}
	if m.Env.Project != args[0] || m.Env.Env != args[1] || m.Service.Name != args[2] {
		return nil, nil, fmt.Errorf("%s requires exact project, environment and service names", command)
	}
	policy, err := loadRestartPolicy(ctx.Cfg.RegistryPath)
	if err != nil {
		return nil, nil, err
	}
	lock := newBoxLock(m.Env, m.Service, args[3])
	lock.setRestart(policy.target(reg, m.Env, m.Service))
	if lock.restartUnit == "" {
		return nil, nil, &ExitError{Code: exitNotGuarded, Err: fmt.Errorf("%s is not an internal service %s may act on", lock.service, command)}
	}
	return m, lock, nil
}

func parseRestartReceipt(out string, status bool) (string, *time.Time, error) {
	f := strings.Fields(out)
	if status && len(f) == 1 && f[0] == "not_applied" {
		return f[0], nil, nil
	}
	if len(f) == 2 && (f[0] == "applied" || f[0] == "undone") {
		if at, err := time.Parse(time.RFC3339Nano, f[1]); err == nil {
			return f[0], &at, nil
		}
	}
	return "", nil, errors.New("restart receipt is incomplete or unknown")
}

func restartError(err error) error {
	var ee *exec.ExitError
	if errors.As(err, &ee) {
		reasons := map[int]string{
			exitLockUnavailable: "canonical box lock unavailable",
			exitLockTimeout:     "canonical box lock could not be acquired",
			exitSuperseded:      "box marker names a different service or deploy attempt",
			exitWatchIncomplete: "box marker or its evidence lacks the finished watch this needs",
			exitNotRestorable:   "the box lacks the revision to put back, or changed since it was read",
			exitBeforeFailed:    "service could not be confirmed failed or unhealthy",
			exitReceiptUnknown:  "restart receipt is incomplete, mismatched or unknown",
		}
		if why, ok := reasons[ee.ExitCode()]; ok {
			return &ExitError{Code: ee.ExitCode(), Err: errors.New(why)}
		}
	}
	return fmt.Errorf("restart result unknown: %w", err)
}

func (l *boxLock) restart(actionID string, status bool) []string {
	return []string{"sh", "-c", l.acquire("-n", true) + l.restartBinding(actionID) + l.restartOperation(status)}
}

func (l *boxLock) restartBinding(actionID string) string {
	id := sha256.Sum256([]byte(actionID))
	header := shellquote.Quote("v1 " + l.service + " " + l.deployID + " " + l.restartUnit)
	return fmt.Sprintf(`receipt="%s/restart-%x.receipt"; expected=%s; `, boxStateDir, id, header)
}

func (l *boxLock) restartOperation(status bool) string {
	var b strings.Builder
	fmt.Fprintf(&b, `if [ -e "$receipt" ] || [ -L "$receipt" ]; then
		[ -f "$receipt" ] && [ ! -L "$receipt" ] || exit %d
		{ IFS= read -r binding && IFS= read -r result && ! IFS= read -r extra; } <"$receipt" &&
		[ "$binding" = "$expected" ] && [ -z "$extra" ] || exit %d
		case "$result" in applied\ *) printf '%%s\n' "$result"; exit 0;; esac
		exit %d
	fi; `, exitReceiptUnknown, exitReceiptUnknown, exitReceiptUnknown)
	b.WriteString(l.checkMarker("passed"))
	if status {
		b.WriteString(`printf 'not_applied\n'`)
		return b.String()
	}
	b.WriteString(l.restartPrecheck())
	if l.drain != nil {
		b.WriteString(l.drain.shell())
	}
	fmt.Fprintf(&b, `
	umask 077
	(set -C; printf '%%s\n' "$expected" >"$receipt") && sync -f "$receipt" || exit %d
	%s </dev/null 9>&- >/dev/null || exit %d
	%s
	at=$(date -u '+%%Y-%%m-%%dT%%H:%%M:%%S.%%NZ') || exit %d
	printf 'applied %%s\n' "$at" >>"$receipt" && sync -f "$receipt" || exit %d
	printf 'applied %%s\n' "$at"`, exitReceiptUnknown, l.restartApply(), exitReceiptUnknown, l.drain.keepDrained(),
		exitReceiptUnknown, exitReceiptUnknown)
	return b.String()
}

func (l *boxLock) setRestart(t restartTarget) {
	l.restartUnit, l.restartDir = t.unit, t.dir
}

// restartPrecheck exits exitBeforeFailed unless the requested health check
// fails, or, with no check requested, the unit or container has failed.
func (l *boxLock) restartPrecheck() string {
	if l.restartCheck != "" {
		return l.restartCheck
	}
	if l.restartDir == "" {
		check := shellquote.Join([]string{"systemctl", "show", "--property=ActiveState", "--value", "--", l.restartUnit})
		return fmt.Sprintf(`state=$(%s </dev/null 9>&-) && [ "$state" = failed ] || exit %d; `, check, exitBeforeFailed)
	}
	read := fmt.Sprintf(`cd %s && id=$(docker compose ps -a -q %s | head -n 1) && [ -n "$id" ] && docker inspect -f '{{.State.Status}}' "$id"`,
		shellquote.Quote(l.restartDir), shellquote.Quote(strings.TrimPrefix(l.restartUnit, "compose:")))
	return fmt.Sprintf(`state=$( (%s) </dev/null 9>&-) || exit %d; case "$state" in exited|dead) ;; *) exit %d;; esac; `,
		read, exitBeforeFailed, exitBeforeFailed)
}

func (l *boxLock) restartApply() string {
	if l.restartDir == "" {
		return shellquote.Join([]string{"systemctl", "--job-mode=fail", "restart", "--", l.restartUnit})
	}
	return fmt.Sprintf("(cd %s && docker compose restart %s)", shellquote.Quote(l.restartDir),
		shellquote.Quote(strings.TrimPrefix(l.restartUnit, "compose:")))
}
