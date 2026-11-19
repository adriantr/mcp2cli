package auth

import (
	"context"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"os/exec"
	"runtime"
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/oauthex"
	"golang.org/x/oauth2"

	"github.com/adriantr/mcp2cli/internal/config"
	"github.com/adriantr/mcp2cli/internal/secrets"
)

// LoginOptions controls the interactive login.
type LoginOptions struct {
	NoBrowser bool
	Out       io.Writer // progress and the authorization URL
	Timeout   time.Duration
	Resolver  *secrets.Resolver
	Version   string
	// OpenURL opens the authorization URL. Defaults to the system browser.
	OpenURL func(string) error
}

// Login prepares an OAuth handler that runs the browser flow when the server
// answers 401, and persists the resulting credentials. The caller connects to
// the server with the returned handler; the first request triggers the flow.
// Call the returned cleanup when done.
func (m *Manager) Login(ctx context.Context, c *config.Connector, opts LoginOptions) (sdkauth.OAuthHandler, func(), error) {
	oc := c.OAuthSettings()

	// Loopback redirect (RFC 8252). 127.0.0.1, not localhost, so the
	// listener and the browser agree on the interface.
	var lc net.ListenConfig
	ln, err := lc.Listen(ctx, "tcp", fmt.Sprintf("127.0.0.1:%d", oc.RedirectPort))
	if err != nil {
		return nil, nil, fmt.Errorf("listen for OAuth callback: %w", err)
	}
	redirect := fmt.Sprintf("http://127.0.0.1:%d/callback", ln.Addr().(*net.TCPAddr).Port)

	type result struct {
		res *sdkauth.AuthorizationResult
		err error
	}
	results := make(chan result, 1)
	srv := &http.Server{
		ReadHeaderTimeout: 10 * time.Second,
		Handler: http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			if r.URL.Path != "/callback" {
				http.NotFound(w, r)
				return
			}
			q := r.URL.Query()
			var res result
			if e := q.Get("error"); e != "" {
				msg := e
				if d := q.Get("error_description"); d != "" {
					msg += ": " + d
				}
				res.err = errors.New("authorization denied: " + msg)
			} else {
				res.res = &sdkauth.AuthorizationResult{Code: q.Get("code"), State: q.Get("state"), Iss: q.Get("iss")}
			}
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			if res.err != nil {
				fmt.Fprintf(w, page, "Authorization failed", html.EscapeString(res.err.Error()))
			} else {
				fmt.Fprintf(w, page, "Authorized", "mcp2cli is now connected to "+html.EscapeString(c.Name)+". You can close this tab.")
			}
			select {
			case results <- res:
			default:
			}
		}),
	}
	go func() { _ = srv.Serve(ln) }()
	cleanup := func() {
		sctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(sctx)
	}

	var resource string
	fetch := func(ctx context.Context, args *sdkauth.AuthorizationArgs) (*sdkauth.AuthorizationResult, error) {
		if u, err := url.Parse(args.URL); err == nil {
			resource = u.Query().Get("resource")
		}
		fmt.Fprintf(opts.Out, "Open this URL to authorize %s:\n\n  %s\n\n", c.Name, args.URL)
		if !opts.NoBrowser {
			open := opts.OpenURL
			if open == nil {
				open = openBrowser
			}
			if err := open(args.URL); err != nil {
				fmt.Fprintf(opts.Out, "(could not open a browser: %v)\n", err)
			}
		}
		fmt.Fprintln(opts.Out, "Waiting for the browser to redirect back...")
		timeout := opts.Timeout
		if timeout == 0 {
			timeout = 5 * time.Minute
		}
		select {
		case r := <-results:
			return r.res, r.err
		case <-time.After(timeout):
			return nil, errors.New("timed out waiting for authorization")
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}

	cfg := &sdkauth.AuthorizationCodeHandlerConfig{
		RedirectURL:              redirect,
		AuthorizationCodeFetcher: fetch,
		RequestRefreshToken:      true,
		AcceptUnadvertisedIss:    true,
		Client:                   m.HTTP,
		NewTokenSource: func(tctx context.Context, oc2 *oauth2.Config, tok *oauth2.Token) (oauth2.TokenSource, error) {
			cr := &Creds{
				ServerURL:    c.URL,
				Resource:     resource,
				ClientID:     oc2.ClientID,
				ClientSecret: oc2.ClientSecret,
				AuthURL:      oc2.Endpoint.AuthURL,
				TokenURL:     oc2.Endpoint.TokenURL,
				AuthStyle:    int(oc2.Endpoint.AuthStyle),
				Scopes:       oc2.Scopes,
				AccessToken:  tok.AccessToken,
				TokenType:    tok.TokenType,
				RefreshToken: tok.RefreshToken,
				Expiry:       tok.Expiry,
				ObtainedAt:   m.Now(),
			}
			if s, ok := tok.Extra("scope").(string); ok && s != "" {
				cr.Scopes = splitScopes(s)
			}
			unlock, err := m.lock(c)
			if err != nil {
				return nil, err
			}
			defer unlock()
			if err := m.Save(c, cr); err != nil {
				return nil, fmt.Errorf("save credentials: %w", err)
			}
			return oauth2.StaticTokenSource(tok), nil
		},
	}
	if len(oc.Scopes) > 0 {
		scopes := oc.Scopes
		cfg.ScopeFilter = func([]string) []string { return scopes }
	}
	switch {
	case oc.ClientID != "":
		creds := &oauthex.ClientCredentials{ClientID: oc.ClientID}
		if oc.ClientSecret != "" {
			secret, err := opts.Resolver.Resolve(ctx, oc.ClientSecret)
			if err != nil {
				cleanup()
				return nil, nil, fmt.Errorf("client_secret: %w", err)
			}
			creds.ClientSecretAuth = &oauthex.ClientSecretAuth{ClientSecret: secret}
		}
		cfg.PreregisteredClient = creds
	case oc.ClientMetadataURL != "":
		cfg.ClientIDMetadataDocumentConfig = &sdkauth.ClientIDMetadataDocumentConfig{URL: oc.ClientMetadataURL}
		fallthrough // also allow DCR when the server does not support CIMD
	default:
		cfg.DynamicClientRegistrationConfig = &sdkauth.DynamicClientRegistrationConfig{
			Metadata: &oauthex.ClientRegistrationMetadata{
				ClientName:              "mcp2cli",
				ClientURI:               "https://github.com/adriantr/mcp2cli",
				RedirectURIs:            []string{redirect},
				GrantTypes:              []string{"authorization_code", "refresh_token"},
				ResponseTypes:           []string{"code"},
				TokenEndpointAuthMethod: "none",
				SoftwareID:              "mcp2cli",
				SoftwareVersion:         opts.Version,
			},
		}
	}
	h, err := sdkauth.NewAuthorizationCodeHandler(cfg)
	if err != nil {
		cleanup()
		return nil, nil, err
	}
	return h, cleanup, nil
}

const page = `<!doctype html><meta charset="utf-8"><title>mcp2cli</title>
<body style="font-family:system-ui;max-width:32rem;margin:4rem auto;padding:0 1rem">
<h2>%s</h2><p>%s</p></body>`

// openBrowser opens an authorization URL. The URL comes from the server's
// metadata, so anything but http(s) is refused: `open` and friends would
// happily launch file:// paths or other registered URL handlers.
func openBrowser(u string) error {
	pu, err := url.Parse(u)
	if err != nil || (pu.Scheme != "https" && pu.Scheme != "http") || pu.Host == "" {
		return fmt.Errorf("refusing to open non-http(s) URL %q", u)
	}
	u = pu.String()
	var cmd *exec.Cmd
	switch runtime.GOOS {
	case "darwin":
		cmd = exec.Command("open", u) //nolint:gosec,noctx // validated http(s) URL; the browser must outlive ctx
	case "windows":
		cmd = exec.Command("rundll32", "url.dll,FileProtocolHandler", u) //nolint:gosec,noctx // validated http(s) URL; the browser must outlive ctx
	default:
		cmd = exec.Command("xdg-open", u) //nolint:gosec,noctx // validated http(s) URL; the browser must outlive ctx
	}
	return cmd.Start()
}
