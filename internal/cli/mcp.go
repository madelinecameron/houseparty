package cli

import (
	"errors"
	"flag"
	"fmt"

	"github.com/madelinecameron/houseparty/internal/mcp"
)

var cmdMCP = &Command{
	Name:  "mcp",
	Args:  "[--allow-registry-writes] [--allow-worktree-reads] [--allow-local-exec] [--allow-live-inventory]",
	Short: "Run the Model Context Protocol server (stdio) for agents",
	Long: `Start an MCP server on stdio with offline discovery and planning.
Use a trusted MCP client and registry.

  --allow-registry-writes  Enable manifest registration.
  --allow-worktree-reads   Enable static inspection of local working copies.
  --allow-local-exec       Enable project commands in local working copies.
  --allow-live-inventory   Enable live status and cost.`,
	Run: runMCP,
}

func runMCP(ctx *Context, args []string) error {
	var permissions mcp.Permissions
	fs := flag.NewFlagSet("mcp", flag.ContinueOnError)
	fs.SetOutput(ctx.Err)
	fs.BoolVar(&permissions.RegistryWrites, "allow-registry-writes", false, "enable manifest registration")
	fs.BoolVar(&permissions.WorktreeReads, "allow-worktree-reads", false, "enable static working copy inspection")
	fs.BoolVar(&permissions.LocalExec, "allow-local-exec", false, "enable local project commands")
	fs.BoolVar(&permissions.LiveInventory, "allow-live-inventory", false, "enable live status and cost")
	if err := fs.Parse(args); err != nil {
		if errors.Is(err, flag.ErrHelp) {
			return nil
		}
		return err
	}
	if fs.NArg() != 0 {
		return fmt.Errorf("mcp takes no positional arguments")
	}
	srv := &mcp.Server{Cfg: ctx.Cfg, Permissions: permissions, Version: Version}
	fmt.Fprintln(ctx.Err, "houseparty mcp server ready (stdio)")
	return srv.Serve(ctx.In, ctx.Out)
}
