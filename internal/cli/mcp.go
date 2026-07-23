package cli

import (
	"fmt"
	"os"

	"houseparty/internal/mcp"
)

var cmdMCP = &Command{
	Name:  "mcp",
	Args:  "",
	Short: "Run the Model Context Protocol server (stdio) for agents",
	Long: `Start an MCP server on stdio exposing houseparty as typed tools:
houseparty_ls, houseparty_find, houseparty_status, houseparty_register,
houseparty_join_command, houseparty_deploy_plan.

Register it with an MCP client, for example:

  claude mcp add houseparty -- houseparty mcp

Read/plan tools act freely; join and deploy return the command to run rather
than executing it, and register writes manifest pointers, never secret values.`,
	Run: runMCP,
}

func runMCP(ctx *Context, args []string) error {
	srv := &mcp.Server{
		Cfg:      ctx.Cfg,
		Resolver: ctx.Resolver,
		Version:  Version,
	}
	fmt.Fprintln(os.Stderr, "houseparty mcp server ready (stdio)")
	return srv.Serve(os.Stdin, os.Stdout)
}
