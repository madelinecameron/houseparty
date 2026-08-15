// Command houseparty is a Tailscale-native control plane for heterogeneous
// dev/prod infrastructure: a git-backed registry of services plus a CLI (and
// MCP server) to find, join, deploy, and reconcile them.
package main

import (
	"os"

	"github.com/madelinecameron/houseparty/internal/cli"
)

// version is overridden at build time: -ldflags "-X main.version=v0.1.0".
var version = "dev"

func main() {
	cli.Version = version
	os.Exit(cli.Main(os.Args[1:]))
}
