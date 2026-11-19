// Command mcp2cli exposes MCP server tools as command-line commands.
package main

import (
	"context"
	"os"
	"os/signal"
	"syscall"

	"github.com/adriantr/mcp2cli/internal/cli"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	code := cli.New(version).Run(ctx, os.Args[1:])
	stop()
	os.Exit(code)
}
