package cli

import (
	"bufio"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"text/tabwriter"
	"time"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/adriantr/mcp2cli/internal/auth"
	"github.com/adriantr/mcp2cli/internal/cache"
	"github.com/adriantr/mcp2cli/internal/config"
	"github.com/adriantr/mcp2cli/internal/conn"
	"github.com/adriantr/mcp2cli/internal/output"
	"github.com/adriantr/mcp2cli/internal/store"
)

func (a *App) builtins() []*cobra.Command {
	return []*cobra.Command{a.listCmd(), a.syncCmd(), a.authCmd(), a.secretCmd(), a.configCmd()}
}

func (a *App) connectorNames(cmd *cobra.Command, args []string, _ string) ([]string, cobra.ShellCompDirective) {
	return a.cfg.Names(), cobra.ShellCompDirectiveNoFileComp
}

func age(t time.Time) string {
	d := time.Since(t).Round(time.Minute)
	switch {
	case d < time.Minute:
		return "just now"
	case d < time.Hour:
		return fmt.Sprintf("%dm ago", int(d.Minutes()))
	case d < 48*time.Hour:
		return fmt.Sprintf("%dh ago", int(d.Hours()))
	}
	return fmt.Sprintf("%dd ago", int(d.Hours()/24))
}

type listRow struct {
	Name      string `json:"name"`
	Transport string `json:"transport"`
	Target    string `json:"target"`
	Tools     *int   `json:"tools"`
	Synced    string `json:"synced,omitempty"`
	Auth      string `json:"auth"`
}

func (a *App) authState(c *config.Connector) string {
	if !c.UsesOAuth() {
		if c.IsHTTP() && len(c.Headers) > 0 {
			return "headers"
		}
		return "-"
	}
	cr, err := a.Auth.Load(c)
	switch {
	case errors.Is(err, auth.ErrNotLoggedIn):
		return "oauth: not logged in"
	case err != nil:
		return "oauth: " + err.Error()
	case !cr.Expiry.IsZero() && cr.Expiry.Before(time.Now()) && cr.RefreshToken == "":
		return "oauth: expired"
	}
	return "oauth: logged in"
}

func (a *App) listCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "list",
		Short: "List connectors and their cached tool counts",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			var rows []listRow
			for _, n := range a.cfg.Names() {
				c := a.cfg.Connectors[n]
				r := listRow{Name: n, Transport: c.Transport(), Target: describeConnector(c), Auth: a.authState(c)}
				if e := cache.Load(c); e != nil {
					cnt := len(e.Tools)
					r.Tools = &cnt
					r.Synced = e.FetchedAt.Format(time.RFC3339)
				}
				rows = append(rows, r)
			}
			if asJSON {
				if rows == nil {
					rows = []listRow{}
				}
				return output.JSONTo(a.Stdout, rows)
			}
			if len(rows) == 0 {
				fmt.Fprintf(a.Stdout, "No connectors configured. Add some to %s\n", a.cfg.Path)
				return nil
			}
			w := tabwriter.NewWriter(a.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "CONNECTOR\tTRANSPORT\tTOOLS\tSYNCED\tAUTH")
			for _, r := range rows {
				tools, synced := "?", "never"
				if r.Tools != nil {
					tools = fmt.Sprint(*r.Tools)
					t, _ := time.Parse(time.RFC3339, r.Synced)
					synced = age(t)
				}
				fmt.Fprintf(w, "%s\t%s\t%s\t%s\t%s\n", r.Name, r.Transport, tools, synced, r.Auth)
			}
			return w.Flush()
		},
	}
	cmd.Flags().BoolVar(&asJSON, "json", false, "print JSON")
	return cmd
}

func (a *App) syncCmd() *cobra.Command {
	return &cobra.Command{
		Use:               "sync [connector...]",
		Short:             "Refresh cached tool lists (all connectors by default)",
		ValidArgsFunction: a.connectorNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			names := args
			if len(names) == 0 {
				names = a.cfg.Names()
			}
			type res struct {
				name string
				e    *cache.Entry
				err  error
			}
			results := make([]res, len(names))
			var wg sync.WaitGroup
			for i, n := range names {
				c, err := a.cfg.Get(n)
				if err != nil {
					results[i] = res{name: n, err: err}
					continue
				}
				wg.Add(1)
				go func() {
					defer wg.Done()
					e, err := a.sync(cmd.Context(), c)
					results[i] = res{name: n, e: e, err: err}
				}()
			}
			wg.Wait()
			failed := 0
			for _, r := range results {
				if r.err != nil {
					failed++
					fmt.Fprintf(a.Stderr, "✗ %s: %v\n", r.name, r.err)
					continue
				}
				fmt.Fprintf(a.Stdout, "✓ %s: %d tools", r.name, len(r.e.Tools))
				if r.e.Server != "" {
					fmt.Fprintf(a.Stdout, " (%s)", r.e.Server)
				}
				fmt.Fprintln(a.Stdout)
			}
			if failed > 0 {
				return &ExitError{Code: 1}
			}
			return nil
		},
	}
}

func (a *App) authCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "auth", Short: "Log in to OAuth connectors"}

	var noBrowser bool
	login := &cobra.Command{
		Use:               "login <connector>",
		Short:             "Run the OAuth flow in a browser and store the tokens in the OS keychain",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.connectorNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.cfg.Get(args[0])
			if err != nil {
				return err
			}
			if !c.UsesOAuth() {
				return fmt.Errorf("%s does not use OAuth; set `auth: oauth` on it in %s", c.Name, a.cfg.Path)
			}
			ctx := cmd.Context()
			h, cleanup, err := a.Auth.Login(ctx, c, auth.LoginOptions{
				NoBrowser: noBrowser, Out: a.Stderr, Resolver: a.Resolver, Version: a.Version,
			})
			if err != nil {
				return err
			}
			defer cleanup()
			o := a.connOpts()
			o.OAuthHandler = h
			s, err := conn.Connect(ctx, c, o)
			if err != nil {
				return err
			}
			defer s.Close()
			if _, err := a.Auth.Load(c); err != nil {
				return fmt.Errorf("%s: the server did not ask for authorization, so no token was stored", c.Name)
			}
			fmt.Fprintf(a.Stdout, "✓ logged in to %s\n", c.Name)
			if tools, err := conn.ListTools(ctx, s); err == nil {
				if _, err := cache.Save(c, conn.ServerName(s), tools); err == nil {
					fmt.Fprintf(a.Stdout, "✓ %s: %d tools\n", c.Name, len(tools))
				}
			}
			return nil
		},
	}
	login.Flags().BoolVar(&noBrowser, "no-browser", false, "print the URL instead of opening a browser")

	status := &cobra.Command{
		Use:               "status [connector...]",
		Short:             "Show login state and token expiry (never the token)",
		ValidArgsFunction: a.connectorNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			names := args
			if len(names) == 0 {
				for _, n := range a.cfg.Names() {
					if a.cfg.Connectors[n].UsesOAuth() {
						names = append(names, n)
					}
				}
			}
			w := tabwriter.NewWriter(a.Stdout, 0, 0, 2, ' ', 0)
			fmt.Fprintln(w, "CONNECTOR\tSTATE\tEXPIRES\tREFRESH\tSCOPES")
			for _, n := range names {
				c, err := a.cfg.Get(n)
				if err != nil {
					return err
				}
				cr, err := a.Auth.Load(c)
				if err != nil {
					fmt.Fprintf(w, "%s\t%s\t-\t-\t-\n", n, strings.TrimPrefix(a.authState(c), "oauth: "))
					continue
				}
				exp := "never"
				if !cr.Expiry.IsZero() {
					exp = cr.Expiry.Local().Format(time.DateTime)
				}
				refresh := "no"
				if cr.RefreshToken != "" {
					refresh = "yes"
				}
				scopes := strings.Join(cr.Scopes, " ")
				if scopes == "" {
					scopes = "-"
				}
				fmt.Fprintf(w, "%s\tlogged in\t%s\t%s\t%s\n", n, exp, refresh, scopes)
			}
			return w.Flush()
		},
	}

	logout := &cobra.Command{
		Use:               "logout <connector>",
		Short:             "Delete stored tokens for a connector",
		Args:              cobra.ExactArgs(1),
		ValidArgsFunction: a.connectorNames,
		RunE: func(cmd *cobra.Command, args []string) error {
			c, err := a.cfg.Get(args[0])
			if err != nil {
				return err
			}
			if err := a.Auth.Delete(c); err != nil && !errors.Is(err, store.ErrNotFound) {
				return err
			}
			fmt.Fprintf(a.Stdout, "✓ logged out of %s\n", c.Name)
			return nil
		},
	}
	cmd.AddCommand(login, status, logout)
	return cmd
}

func (a *App) secretCmd() *cobra.Command {
	cmd := &cobra.Command{
		Use:   "secret",
		Short: "Store secrets in the OS keychain for keyring:NAME references",
	}
	set := &cobra.Command{
		Use:   "set <name>",
		Short: "Store a secret (prompted without echo, or read from stdin)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			val, err := a.readSecret(args[0])
			if err != nil {
				return err
			}
			if val == "" {
				return errors.New("empty value; nothing stored")
			}
			s, err := a.Store()
			if err != nil {
				return err
			}
			if err := s.Set(store.SecretKey(args[0]), "mcp2cli secret: "+args[0], []byte(val)); err != nil {
				return err
			}
			fmt.Fprintf(a.Stdout, "✓ stored %s (use keyring:%s in config)\n", args[0], args[0])
			return nil
		},
	}
	rm := &cobra.Command{
		Use:   "rm <name>",
		Short: "Delete a secret",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			s, err := a.Store()
			if err != nil {
				return err
			}
			if err := s.Delete(store.SecretKey(args[0])); err != nil {
				if errors.Is(err, store.ErrNotFound) {
					return fmt.Errorf("secret %q not found", args[0])
				}
				return err
			}
			fmt.Fprintf(a.Stdout, "✓ deleted %s\n", args[0])
			return nil
		},
	}
	ls := &cobra.Command{
		Use:   "ls",
		Short: "List secret names (never values)",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			s, err := a.Store()
			if err != nil {
				return err
			}
			names, err := store.SecretNames(s)
			if err != nil {
				return err
			}
			for _, n := range names {
				fmt.Fprintln(a.Stdout, n)
			}
			return nil
		},
	}
	cmd.AddCommand(set, rm, ls)
	return cmd
}

func (a *App) readSecret(name string) (string, error) {
	if f, ok := a.Stdin.(*os.File); ok && term.IsTerminal(int(f.Fd())) {
		fmt.Fprintf(a.Stderr, "Value for %s: ", name)
		b, err := term.ReadPassword(int(f.Fd()))
		fmt.Fprintln(a.Stderr)
		return string(b), err
	}
	b, err := io.ReadAll(bufio.NewReader(a.Stdin))
	return strings.TrimRight(string(b), "\r\n"), err
}

func (a *App) configCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "config", Short: "Inspect configuration"}
	cmd.AddCommand(&cobra.Command{
		Use:   "path",
		Short: "Print the config file path",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			fmt.Fprintln(a.Stdout, a.cfg.Path)
			return nil
		},
	}, &cobra.Command{
		Use:   "validate",
		Short: "Validate the config file",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			// Loading already validated it; reaching here means it is valid.
			fmt.Fprintf(a.Stdout, "✓ %s: %d connectors\n", a.cfg.Path, len(a.cfg.Names()))
			return nil
		},
	})
	return cmd
}
