package cli

import (
	"encoding/json"
	"fmt"

	"houseparty/internal/registry"
)

// resolve turns positional args into a Match. want indicates whether a service
// component is required ("service"), optional ("optional"), or disallowed ("env").
func (c *Context) resolve(args []string, want string) (*registry.Match, error) {
	reg, err := c.Registry()
	if err != nil {
		return nil, err
	}
	if len(reg.Envs) == 0 {
		return nil, fmt.Errorf("registry at %s is empty — add a manifest or run `houseparty init`", c.Cfg.RegistryPath)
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
