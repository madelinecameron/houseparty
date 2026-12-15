package cli

import (
	"crypto/sha256"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"strings"
	"time"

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
	guardedSSHUser   = regexp.MustCompile(`^[a-z_][a-z_0-9-]*$`)
	expectedDeployID = regexp.MustCompile(`^[0-9a-f]{16}$`)
	operatorActionID = regexp.MustCompile(`^operator:[1-9][0-9]{0,18}/[1-9][0-9]{0,18}$`)
)

var cmdRestartService = &Command{
	Name: "restart-service", Args: "<project> <env> <service> <expected-deploy-id> <action-id> [--status | --guard --expect-unit <unit>]",
	Short: "Restart one opted-in internal service",
	Long: `Requires an exact service, a passed deploy watch and a systemd unit in failed state.
--status reads the action receipt without restarting the service.
--guard with --json and --expect-unit opens a lock session for up to five
minutes. Send check, apply or status, and release on separate lines.
The session starts with a JSON receipt. Each check and operation returns one
more receipt. Release closes the session.
--dry-run prints the planned request without connecting to the box.
Repeating an action ID returns its receipt. An unfinished receipt blocks replay.`,
	Run: runRestartService,
}

type guardedRestart struct {
	Machine string `yaml:"machine"`
	User    string `yaml:"user"`
	Unit    string `yaml:"unit"`
}

type guardedRestarts map[string]guardedRestart

func loadGuardedRestarts(root string) (guardedRestarts, error) {
	data, err := os.ReadFile(filepath.Join(root, "ops", "review-policy.yaml"))
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var policy struct {
		Restarts guardedRestarts `yaml:"guarded_restarts"`
	}
	if err := yaml.Unmarshal(data, &policy); err != nil {
		return nil, fmt.Errorf("read guarded restarts from review policy: %w", err)
	}
	return policy.Restarts, nil
}

func (r guardedRestarts) unit(reg *registry.Registry, env *registry.Env, svc *registry.Service) string {
	ref := registry.Ref{Project: env.Project, Env: env.Env, Service: svc.Name}.String()
	scope, ok := r[ref]
	if !ok {
		return ""
	}
	m := reg.Machine(svc.Machine)
	if m == nil || m.Class != "internal" || scope.Machine != m.Name || svc.Host != m.Name ||
		!guardedSSHUser.MatchString(scope.User) || scope.User != svc.User || svc.SSHJump != "" || (svc.SSHPort != 0 && svc.SSHPort != 22) ||
		(svc.Connect != registry.ConnectSSH && svc.Connect != registry.ConnectTailscaleSSH) ||
		svc.StatusOrDefault() != registry.StatusActive || svc.Deploy == nil || svc.Deploy.Method != "files" ||
		!guardedUnit.MatchString(scope.Unit) {
		return ""
	}
	for other, target := range r {
		if other != ref && target.Machine == scope.Machine && target.Unit == scope.Unit {
			return ""
		}
	}
	return scope.Unit
}

type restartReceipt struct {
	State            string     `json:"state"`
	ActionID         string     `json:"action_id"`
	Service          string     `json:"service"`
	ExpectedDeployID string     `json:"expected_deploy_id"`
	Unit             string     `json:"unit"`
	AppliedAt        *time.Time `json:"applied_at,omitempty"`
}

func runRestartService(ctx *Context, args []string) error {
	status := len(args) == 6 && args[5] == "--status"
	guard := len(args) == 8 && args[5] == "--guard" && args[6] == "--expect-unit"
	if !status && !guard && len(args) != 5 {
		return errors.New("need <project> <env> <service> <expected-deploy-id> <action-id> [--status | --guard --expect-unit <unit>]")
	}
	if guard && (!ctx.JSON || ctx.DryRun) {
		return errors.New("--guard requires --json and a live connection to the configured service")
	}
	if args[2] == "" || !expectedDeployID.MatchString(args[3]) || !operatorActionID.MatchString(args[4]) {
		return errors.New("need an exact service, a 16-digit deploy ID and an Operator action ID")
	}
	reg, err := registry.Load(ctx.Cfg.RegistryPath)
	if err != nil {
		return err
	}
	m, err := reg.Resolve(args[0], args[1], args[2])
	if err != nil {
		return err
	}
	if m.Env.Project != args[0] || m.Env.Env != args[1] || m.Service.Name != args[2] {
		return errors.New("restart-service requires exact project, environment and service names")
	}
	restarts, err := loadGuardedRestarts(ctx.Cfg.RegistryPath)
	if err != nil {
		return err
	}
	lock := newBoxLock(m.Env, m.Service, args[3])
	lock.restartUnit = restarts.unit(reg, m.Env, m.Service)
	if lock.restartUnit == "" {
		return fmt.Errorf("%s has no matching guarded restart in review policy", lock.service)
	}
	if guard && args[7] != lock.restartUnit {
		return fmt.Errorf("%s expected unit differs from the review policy", lock.service)
	}
	r := restartReceipt{State: "planned", ActionID: args[4], Service: lock.service, ExpectedDeployID: lock.deployID, Unit: lock.restartUnit}
	if guard {
		return ctx.runRestartGuard(m.Service, lock, r)
	}
	if !ctx.DryRun {
		out, err := ctx.onBox(m.Service, lock.restart(r.ActionID, status))
		if err != nil {
			return restartError(err)
		}
		r.State, r.AppliedAt, err = parseRestartReceipt(out, status)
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

func parseRestartReceipt(out string, status bool) (string, *time.Time, error) {
	f := strings.Fields(out)
	if status && len(f) == 1 && f[0] == "not_applied" {
		return f[0], nil, nil
	}
	if len(f) == 2 && f[0] == "applied" {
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
			exitWatchIncomplete: "box marker lacks a passed watch for this unit",
			exitBeforeFailed:    "systemd unit could not be confirmed failed",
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
	check := shellquote.Join([]string{"systemctl", "show", "--property=ActiveState", "--value", "--", l.restartUnit})
	apply := shellquote.Join([]string{"systemctl", "--job-mode=fail", "restart", "--", l.restartUnit})
	fmt.Fprintf(&b, `state=$(%s </dev/null 9>&-) && [ "$state" = failed ] || exit %d
	umask 077
	(set -C; printf '%%s\n' "$expected" >"$receipt") && sync -f "$receipt" || exit %d
	%s </dev/null 9>&- >/dev/null || exit %d
	at=$(date -u '+%%Y-%%m-%%dT%%H:%%M:%%S.%%NZ') || exit %d
	printf 'applied %%s\n' "$at" >>"$receipt" && sync -f "$receipt" || exit %d
	printf 'applied %%s\n' "$at"`, check, exitBeforeFailed, exitReceiptUnknown, apply, exitReceiptUnknown, exitReceiptUnknown, exitReceiptUnknown)
	return b.String()
}
