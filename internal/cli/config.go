package cli

import (
	"fmt"

	"github.com/madelinecameron/houseparty/internal/config"
	"github.com/madelinecameron/houseparty/internal/ui"
)

var cmdConfig = &Command{
	Name:  "config",
	Args:  "[init]",
	Short: "Show resolved configuration, or write a starter config file",
	Long: `Print the effective configuration and where it came from. With the
'init' argument, write a starter ~/.houseparty/config.yaml.

  houseparty config
  houseparty config init`,
	Run: runConfig,
}

func runConfig(ctx *Context, args []string) error {
	if len(args) >= 1 && args[0] == "init" {
		if p := ctx.Cfg.SourcePath(); p != "" {
			return fmt.Errorf("config already exists at %s", p)
		}
		if err := ctx.Cfg.Save(); err != nil {
			return err
		}
		fmt.Fprintln(ctx.Out, ui.OK("wrote "+config.ConfigDir()+"/config.yaml"))
		return nil
	}

	w := ctx.Out
	src := ctx.Cfg.SourcePath()
	if src == "" {
		src = ui.Dim("(defaults; no config file)")
	}
	fmt.Fprintf(w, "%-18s %s\n", "config file", src)
	fmt.Fprintf(w, "%-18s %s\n", "registry_path", ctx.Cfg.RegistryPath)
	fmt.Fprintf(w, "%-18s %s\n", "stack_dir", orDash(ctx.Cfg.StackDir))
	fmt.Fprintf(w, "%-18s %s\n", "tailnet", orDash(ctx.Cfg.Tailnet))
	fmt.Fprintf(w, "%-18s %s\n", "default_ssh_user", orDash(ctx.Cfg.DefaultSSHUser))
	fmt.Fprintf(w, "%-18s %s / %s / %s\n", "provider creds",
		ctx.Cfg.Providers.HetznerTokenEnv, ctx.Cfg.Providers.VultrTokenEnv, ctx.Cfg.Providers.RenderTokenEnv)
	return nil
}
