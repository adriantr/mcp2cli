package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"slices"
	"strings"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/spf13/cobra"

	"github.com/adriantr/mcp2cli/internal/cache"
	"github.com/adriantr/mcp2cli/internal/config"
	"github.com/adriantr/mcp2cli/internal/conn"
	"github.com/adriantr/mcp2cli/internal/output"
	"github.com/adriantr/mcp2cli/internal/schema"
)

const defaultCallTimeout = 60 * time.Second

func (a *App) connOpts() conn.Options {
	return conn.Options{Version: a.Version, Resolver: a.Resolver, Auth: a.Auth}
}

// sync connects, lists tools and refreshes the cache.
func (a *App) sync(ctx context.Context, c *config.Connector) (*cache.Entry, error) {
	ctx, cancel := context.WithTimeout(ctx, durationOr(c.Timeout, defaultCallTimeout))
	defer cancel()
	s, err := conn.Connect(ctx, c, a.connOpts())
	if err != nil {
		return nil, err
	}
	defer s.Close()
	tools, err := conn.ListTools(ctx, s)
	if err != nil {
		return nil, fmt.Errorf("%s: list tools: %w", c.Name, err)
	}
	return cache.Save(c, conn.ServerName(s), tools)
}

// tools returns the connector's tools from the cache, refreshing it when it
// is missing, stale, or does not contain the requested tool. During shell
// completion the network is only used when there is no cache at all.
func (a *App) tools(ctx context.Context, c *config.Connector, want string, completing bool) ([]*mcp.Tool, error) {
	e := cache.Load(c)
	need := e == nil
	if !completing && e != nil {
		need = !e.Fresh(cache.DefaultTTL) || (want != "" && !hasTool(e.Tools, want))
	}
	if !need {
		return e.Tools, nil
	}
	fresh, err := a.sync(ctx, c)
	if err == nil {
		return fresh.Tools, nil
	}
	if e != nil {
		if !completing {
			fmt.Fprintf(a.Stderr, "warning: %v; using tool list cached %s\n", err, e.FetchedAt.Local().Format(time.DateTime))
		}
		return e.Tools, nil
	}
	return nil, err
}

func hasTool(tools []*mcp.Tool, name string) bool {
	return slices.ContainsFunc(tools, func(t *mcp.Tool) bool {
		return t.Name == name || schema.FlagName(t.Name) == name
	})
}

func (a *App) connectorCommand(ctx context.Context, c *config.Connector, want string, completing bool) *cobra.Command {
	cmd := &cobra.Command{
		Use:   c.Name + " <tool> [flags]",
		Short: describeConnector(c),
		Args:  cobra.ArbitraryArgs,
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) > 0 {
				return fmt.Errorf("unknown tool %q for %s; run `mcp2cli %s --help` or `mcp2cli sync %s`", args[0], c.Name, c.Name, c.Name)
			}
			return cmd.Help()
		},
	}
	// Help on the connector itself should not be blocked by a load error.
	if want == "help" || want == "--help" || want == "-h" {
		want = ""
	}
	tools, err := a.tools(ctx, c, want, completing)
	if err != nil {
		cmd.RunE = func(*cobra.Command, []string) error { return err }
		cmd.DisableFlagParsing = true
		return cmd
	}
	slices.SortFunc(tools, func(x, y *mcp.Tool) int { return strings.Compare(x.Name, y.Name) })
	for _, t := range tools {
		cmd.AddCommand(a.toolCommand(c, t))
	}
	return cmd
}

var toolReserved = []string{"json", "output", "timeout", "schema", "help", "config"}

func (a *App) toolCommand(c *config.Connector, t *mcp.Tool) *cobra.Command {
	sch, perr := schema.Parse(t.InputSchema)
	desc := strings.TrimSpace(t.Description)
	short, _, _ := strings.Cut(desc, "\n")
	if t.Title != "" && short == "" {
		short = t.Title
	}
	if len(short) > 100 {
		short = short[:97] + "..."
	}
	var (
		jsonArg   string
		format    string
		timeout   time.Duration
		showSchma bool
	)
	cmd := &cobra.Command{
		Use:   t.Name + " [flags]",
		Short: short,
		Long:  desc,
		Args:  cobra.NoArgs,
	}
	if alias := schema.FlagName(t.Name); alias != t.Name && alias != "" {
		cmd.Aliases = []string{alias}
	}
	f := cmd.Flags()
	f.SortFlags = false
	f.StringVar(&jsonArg, "json", "", "arguments as a JSON object; '-' reads stdin, '@file' reads a file. Flags override its fields")
	f.StringVarP(&format, "output", "o", "text", "output format: text|json|raw")
	f.DurationVar(&timeout, "timeout", durationOr(c.Timeout, defaultCallTimeout), "call timeout")
	f.BoolVar(&showSchma, "schema", false, "print the tool's input schema and exit")
	// Required properties are checked in bind.Args, not with cobra's required
	// flags, because they may also come from --json.
	bind := schema.Bind(f, sch, toolReserved...)
	for name, p := range sch.Properties {
		vals := schema.EnumOf(p)
		if len(vals) == 0 {
			continue
		}
		_ = cmd.RegisterFlagCompletionFunc(bind.FlagFor(name), cobra.FixedCompletions(vals, cobra.ShellCompDirectiveNoFileComp))
	}

	cmd.RunE = func(cmd *cobra.Command, _ []string) error {
		if showSchma {
			return output.JSONTo(a.Stdout, t.InputSchema)
		}
		if perr != nil {
			return fmt.Errorf("tool %s has an unreadable input schema: %w", t.Name, perr)
		}
		fmtv, err := output.ParseFormat(format)
		if err != nil {
			return err
		}
		base, err := a.readJSONArg(jsonArg)
		if err != nil {
			return err
		}
		args, err := bind.Args(base)
		if err != nil {
			return err
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
		defer cancel()
		s, err := conn.Connect(ctx, c, a.connOpts())
		if err != nil {
			return err
		}
		defer s.Close()
		res, err := s.CallTool(ctx, &mcp.CallToolParams{Name: t.Name, Arguments: args})
		if err != nil {
			return fmt.Errorf("%s %s: %w", c.Name, t.Name, s.Explain(err))
		}
		if res.IsError {
			_ = output.Write(a.Stderr, res, fmtv)
			return &ExitError{Code: 1}
		}
		return output.Write(a.Stdout, res, fmtv)
	}
	return cmd
}

func (a *App) readJSONArg(v string) (map[string]any, error) {
	if v == "" {
		return nil, nil
	}
	var data []byte
	var err error
	switch {
	case v == "-":
		data, err = io.ReadAll(a.Stdin)
	case strings.HasPrefix(v, "@"):
		data, err = os.ReadFile(v[1:])
	default:
		data = []byte(v)
	}
	if err != nil {
		return nil, fmt.Errorf("--json: %w", err)
	}
	var m map[string]any
	if err := json.Unmarshal(data, &m); err != nil {
		return nil, fmt.Errorf("--json: must be a JSON object: %w", err)
	}
	return m, nil
}
