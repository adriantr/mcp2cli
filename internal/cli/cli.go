// Package cli wires the mcp2cli command tree.
//
//	mcp2cli <connector> <tool> [--flag value ...]
//
// Connector commands come from the config file; tool commands and their flags
// come from each connector's cached tool list.
package cli

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/adriantr/mcp2cli/internal/auth"
	"github.com/adriantr/mcp2cli/internal/config"
	"github.com/adriantr/mcp2cli/internal/secrets"
	"github.com/adriantr/mcp2cli/internal/store"
)

type App struct {
	Version  string
	Stdin    io.Reader
	Stdout   io.Writer
	Stderr   io.Writer
	Resolver *secrets.Resolver
	Auth     *auth.Manager
	// Store opens the keyring used by `secret` commands.
	Store func() (store.Store, error)

	cfg *config.Config
}

func New(version string) *App {
	return &App{
		Version:  version,
		Stdin:    os.Stdin,
		Stdout:   os.Stdout,
		Stderr:   os.Stderr,
		Resolver: secrets.New(),
		Auth:     auth.NewManager(),
		Store:    store.Default,
	}
}

// ExitError carries a process exit code without an extra message.
type ExitError struct{ Code int }

func (e *ExitError) Error() string { return fmt.Sprintf("exit %d", e.Code) }

// Run executes the CLI and returns the process exit code.
func (a *App) Run(ctx context.Context, args []string) int {
	err := a.run(ctx, args)
	var ee *ExitError
	switch {
	case err == nil:
		return 0
	case errors.As(err, &ee):
		return ee.Code
	default:
		fmt.Fprintln(a.Stderr, "error:", err)
		return 1
	}
}

func (a *App) run(ctx context.Context, args []string) error {
	cfgPath, target, tool, completing := prescan(args)
	if cfgPath == "" {
		cfgPath = config.DefaultPath()
	}
	cfg, err := config.Load(cfgPath)
	if err != nil {
		return err
	}
	a.cfg = cfg

	root := &cobra.Command{
		Use:   "mcp2cli",
		Short: "Use MCP servers as command-line tools",
		Long: "mcp2cli exposes the tools of MCP servers as commands:\n\n" +
			"  mcp2cli <connector> <tool> [--param value ...]\n\n" +
			"Connectors are defined in " + cfgPath + ".",
		Version:       a.Version,
		SilenceUsage:  true,
		SilenceErrors: true,
	}
	root.SetIn(a.Stdin)
	root.SetOut(a.Stdout)
	root.SetErr(a.Stderr)
	root.PersistentFlags().String("config", cfgPath, "config file (env MCP2CLI_CONFIG)")
	root.AddGroup(
		&cobra.Group{ID: "connectors", Title: "Connectors:"},
		&cobra.Group{ID: "builtin", Title: "Commands:"},
	)
	root.SetHelpCommandGroupID("builtin")
	root.SetCompletionCommandGroupID("builtin")

	for _, c := range a.builtins() {
		c.GroupID = "builtin"
		root.AddCommand(c)
	}
	for _, name := range cfg.Names() {
		c := cfg.Connectors[name]
		var cmd *cobra.Command
		if name == target {
			cmd = a.connectorCommand(ctx, c, tool, completing)
		} else {
			cmd = a.connectorStub(c)
		}
		cmd.GroupID = "connectors"
		root.AddCommand(cmd)
	}
	root.SetArgs(args)
	return root.ExecuteContext(ctx)
}

// prescan finds --config and the first two positional arguments before
// cobra parses anything, so only the requested connector's tools are loaded.
func prescan(args []string) (cfgPath, target, tool string, completing bool) {
	var pos []string
	for i := 0; i < len(args); i++ {
		a := args[i]
		switch {
		case a == "__complete" || a == "__completeNoDesc":
			completing = true
		case a == "--config" && i+1 < len(args):
			cfgPath = args[i+1]
			i++
		case strings.HasPrefix(a, "--config="):
			cfgPath = strings.TrimPrefix(a, "--config=")
		case a == "--":
			pos = append(pos, args[i+1:]...)
			i = len(args)
		case strings.HasPrefix(a, "-"):
		default:
			pos = append(pos, a)
		}
		if len(pos) >= 2 {
			break
		}
	}
	if len(pos) > 0 {
		target = pos[0]
	}
	if len(pos) > 1 {
		tool = pos[1]
	}
	return
}

func describeConnector(c *config.Connector) string {
	if c.IsHTTP() {
		s := c.URL
		if c.UsesOAuth() {
			s += " (oauth)"
		}
		return s
	}
	return strings.TrimSpace(c.Command + " " + strings.Join(c.Args, " "))
}

// connectorStub is a lightweight placeholder so the root help lists every
// connector without loading their tools.
func (a *App) connectorStub(c *config.Connector) *cobra.Command {
	return &cobra.Command{
		Use:                c.Name + " <tool> [flags]",
		Short:              describeConnector(c),
		DisableFlagParsing: true,
		RunE:               func(*cobra.Command, []string) error { return nil },
	}
}

func durationOr(s string, def time.Duration) time.Duration {
	if d, err := time.ParseDuration(s); err == nil && d > 0 {
		return d
	}
	return def
}
