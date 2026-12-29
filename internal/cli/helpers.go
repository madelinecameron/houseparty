package cli

import (
	"encoding/json"
	"fmt"
	"strings"

	"github.com/madelinecameron/houseparty/internal/registry"
)

// resolve turns positional args into a Match. want indicates whether a service
// component is required ("service"), optional ("optional"), or disallowed ("env").
func (c *Context) resolve(args []string, want string) (*registry.Match, error) {
	reg, err := c.Registry()
	if err != nil {
		return nil, err
	}
	if len(reg.Envs) == 0 {
		return nil, fmt.Errorf("registry at %s is empty — add a manifest or run `houseparty register`", c.Cfg.RegistryPath)
	}
	if len(args) < 2 {
		return nil, fmt.Errorf("need <project> <env>%s", serviceSuffix(want))
	}
	project, env := args[0], args[1]
	service := ""
	if len(args) >= 3 {
		if want == "env" {
			return nil, fmt.Errorf("this command operates on a whole env; drop the service argument")
		}
		service = args[2]
	}
	if want == "service" && service == "" {
		return nil, fmt.Errorf("need <project> <env> <service>")
	}
	return reg.Resolve(project, env, service)
}

// actionArgs checks the entire target before any name is resolved.
func actionArgs(args []string, usage string, minArgs, maxArgs int) error {
	for _, arg := range args {
		if strings.HasPrefix(arg, "-") {
			return fmt.Errorf("unknown option %q. Usage %s", arg, usage)
		}
		if strings.TrimSpace(arg) == "" {
			return fmt.Errorf("target names must be nonempty. Usage %s", usage)
		}
	}
	if len(args) < minArgs || len(args) > maxArgs {
		return fmt.Errorf("usage: %s", usage)
	}
	return nil
}

// selectEnvs scopes a registry-wide reporter to its positional args. It is the
// shape every reporter shares — status, cost, tags and provenance all accept
// "everything", one project, one env, or one service — so they resolve scope
// here rather than each hand-rolling the same switch.
//
// The returned service name is empty unless a third argument narrowed the
// scope; callers filter their per-service loop on it.
func selectEnvs(reg *registry.Registry, args []string) ([]*registry.Env, string, error) {
	switch {
	case len(args) >= 3:
		m, err := reg.Resolve(args[0], args[1], args[2])
		if err != nil {
			return nil, "", err
		}
		return []*registry.Env{m.Env}, m.Service.Name, nil
	case len(args) == 2:
		m, err := reg.Resolve(args[0], args[1], "")
		if err != nil {
			return nil, "", err
		}
		return []*registry.Env{m.Env}, "", nil
	case len(args) == 1:
		proj, err := pickProject(reg, args[0])
		if err != nil {
			return nil, "", err
		}
		return reg.EnvsOf(proj), "", nil
	default:
		return reg.Envs, "", nil
	}
}

// errWholeEnv is the refusal a whole-env reporter gives when handed a service.
// Saying so beats silently ignoring the argument and printing the whole env as
// though it had been honored.
func errWholeEnv(cmd string) error {
	return fmt.Errorf("%s operates on a whole env; drop the service argument", cmd)
}

func serviceSuffix(want string) string {
	switch want {
	case "service":
		return " <service>"
	case "optional":
		return " [service]"
	default:
		return ""
	}
}

func (c *Context) writeJSON(v any) error {
	enc := json.NewEncoder(c.Out)
	enc.SetIndent("", "  ")
	return enc.Encode(v)
}
