package cli

import (
	"fmt"
	"os"

	"github.com/madelinecameron/houseparty/internal/mcp"
)

var cmdMCP = &Command{
	Name:  "mcp",
	Args:  "",
	Short: "Run the Model Context Protocol server (stdio) for agents",
	Long: `Start an MCP server on stdio. Use a trusted client and working tree.
Join and deploy generate plans. Register writes manifests. The development
tools can run project commands and read stored logins, including TOTP seeds.

Register with an MCP client, for example:

  claude mcp add houseparty -- houseparty mcp`,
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
