// Package conn opens MCP client sessions for connectors.
package conn

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"
	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/adriantr/mcp2cli/internal/auth"
	"github.com/adriantr/mcp2cli/internal/config"
	"github.com/adriantr/mcp2cli/internal/nettls"
	"github.com/adriantr/mcp2cli/internal/secrets"
)

type Options struct {
	Version  string
	Resolver *secrets.Resolver
	Auth     *auth.Manager
	// OAuthHandler overrides the default runtime handler (used by `auth login`).
	OAuthHandler sdkauth.OAuthHandler
	// Stderr receives stdio server stderr. Nil writes it to a log file.
	Stderr io.Writer
}

// Session is a client session that can explain HTTP errors with the
// server's own error message.
type Session struct {
	*mcp.ClientSession
	diag *diagnostics
}

// Explain appends the server's error body, if one was captured, to err.
// The SDK only surfaces error bodies that are well-formed JSON-RPC responses;
// servers that answer with "id": null (Slack, for one) otherwise produce a
// bare "Bad Request".
func (s *Session) Explain(err error) error { return s.diag.explain(err) }

// Connect starts or dials the connector and completes the MCP handshake.
func Connect(ctx context.Context, c *config.Connector, o Options) (*Session, error) {
	client := mcp.NewClient(&mcp.Implementation{Name: "mcp2cli", Version: o.Version}, nil)
	d := &diagnostics{}
	var t mcp.Transport
	var err error
	if c.IsStdio() {
		t, err = stdio(ctx, c, o)
	} else {
		t, err = streamable(ctx, c, o, d)
	}
	if err != nil {
		return nil, err
	}
	s, err := client.Connect(ctx, t, nil)
	if err != nil {
		return nil, fmt.Errorf("%s: connect: %w%s", c.Name, d.explain(err), hint(c))
	}
	return &Session{ClientSession: s, diag: d}, nil
}

// diagnostics records the last HTTP error body seen by the transport.
type diagnostics struct {
	mu   sync.Mutex
	last string
}

func (d *diagnostics) record(msg string) {
	d.mu.Lock()
	d.last = msg
	d.mu.Unlock()
}

func (d *diagnostics) explain(err error) error {
	if err == nil || d == nil {
		return err
	}
	d.mu.Lock()
	msg := d.last
	d.mu.Unlock()
	if msg == "" || strings.Contains(err.Error(), msg) {
		return err
	}
	return fmt.Errorf("%w (server said: %s)", err, msg)
}

// errorMessage extracts a readable message from an HTTP error body.
func errorMessage(body []byte) string {
	var v struct {
		Error any `json:"error"`
		Msg   any `json:"message"`
	}
	if json.Unmarshal(body, &v) == nil {
		switch e := v.Error.(type) {
		case map[string]any:
			if m, ok := e["message"].(string); ok && m != "" {
				return m
			}
		case string:
			if desc, ok := v.Msg.(string); ok && desc != "" {
				return e + ": " + desc
			}
			return e
		}
		if m, ok := v.Msg.(string); ok && m != "" {
			return m
		}
	}
	s := strings.TrimSpace(string(body))
	if strings.HasPrefix(s, "<") { // HTML error page: not useful
		return ""
	}
	if len(s) > 300 {
		s = s[:300] + "..."
	}
	return s
}

func hint(c *config.Connector) string {
	if c.IsStdio() {
		return fmt.Sprintf(" (server log: %s)", LogPath(c.Name))
	}
	return ""
}

// LogPath is where a stdio server's stderr is written.
func LogPath(name string) string {
	return filepath.Join(config.CacheDir(), "logs", name+".log")
}

func stdio(ctx context.Context, c *config.Connector, o Options) (mcp.Transport, error) {
	env, err := o.Resolver.ResolveMap(ctx, c.Env)
	if err != nil {
		return nil, fmt.Errorf("%s: env: %w", c.Name, err)
	}
	// Args may use ${VAR} interpolation but secrets belong in env: process
	// arguments are visible to every user via ps.
	args := make([]string, len(c.Args))
	for i, a := range c.Args {
		if args[i], err = o.Resolver.Resolve(ctx, a); err != nil {
			return nil, fmt.Errorf("%s: args[%d]: %w", c.Name, i, err)
		}
	}
	// Not CommandContext: the transport closes stdin and terminates the
	// process gracefully on session close.
	cmd := exec.Command(c.Command, args...) //nolint:gosec,noctx // runs the configured server; the transport ends it gracefully on close
	cmd.Dir = c.Cwd
	cmd.Env = os.Environ()
	keys := make([]string, 0, len(env))
	for k := range env {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		cmd.Env = append(cmd.Env, k+"="+env[k])
	}
	if o.Stderr != nil {
		cmd.Stderr = o.Stderr
	} else if f, err := openLog(c.Name); err == nil {
		cmd.Stderr = f // closed by the OS when the process exits; fine for a CLI
	}
	return &mcp.CommandTransport{Command: cmd, TerminateDuration: 2 * time.Second}, nil
}

func openLog(name string) (*os.File, error) {
	p := LogPath(name)
	if err := os.MkdirAll(filepath.Dir(p), 0o700); err != nil {
		return nil, err
	}
	// Keep the log small: truncate when it grows past 1 MiB.
	if fi, err := os.Stat(p); err == nil && fi.Size() > 1<<20 {
		_ = os.Truncate(p, 0)
	}
	f, err := os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o600) //nolint:gosec // G304: path built from the cache dir
	if err != nil {
		return nil, err
	}
	fmt.Fprintf(f, "\n--- %s ---\n", time.Now().Format(time.RFC3339))
	return f, nil
}

func streamable(ctx context.Context, c *config.Connector, o Options, d *diagnostics) (mcp.Transport, error) {
	headers, err := o.Resolver.ResolveMap(ctx, c.Headers)
	if err != nil {
		return nil, fmt.Errorf("%s: headers: %w", c.Name, err)
	}
	t := &mcp.StreamableClientTransport{
		Endpoint:             c.URL,
		HTTPClient:           &http.Client{Transport: &headerTransport{base: nettls.Transport(), headers: headers, diag: d}},
		DisableStandaloneSSE: true, // one-shot CLI calls do not need server-initiated messages
		MaxRetries:           1,
	}
	switch {
	case o.OAuthHandler != nil:
		t.OAuthHandler = o.OAuthHandler
	case c.UsesOAuth():
		t.OAuthHandler = &auth.RuntimeHandler{M: o.Auth, Connector: c}
	}
	return t, nil
}

type headerTransport struct {
	base    http.RoundTripper
	headers map[string]string
	diag    *diagnostics
}

func (t *headerTransport) RoundTrip(r *http.Request) (*http.Response, error) {
	if len(t.headers) > 0 {
		r = r.Clone(r.Context())
		for k, v := range t.headers {
			r.Header.Set(k, v)
		}
	}
	resp, err := t.base.RoundTrip(r)
	if err != nil || t.diag == nil {
		return resp, err
	}
	if resp.StatusCode < 400 {
		t.diag.record("") // a later failure must not be explained by an earlier one
		return resp, nil
	}
	// Peek at the error body for a readable message, then hand the SDK an
	// identical body so its own handling (OAuth challenges etc.) is unchanged.
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	_ = resp.Body.Close()
	resp.Body = io.NopCloser(bytes.NewReader(body))
	if msg := errorMessage(body); msg != "" {
		t.diag.record(fmt.Sprintf("HTTP %d: %s", resp.StatusCode, msg))
	}
	return resp, nil
}

// ListTools returns all tools, following pagination.
func ListTools(ctx context.Context, s *Session) ([]*mcp.Tool, error) {
	var tools []*mcp.Tool
	for t, err := range s.Tools(ctx, nil) {
		if err != nil {
			return nil, s.Explain(err)
		}
		tools = append(tools, t)
	}
	return tools, nil
}

// ServerName returns "name version" from the initialize result.
func ServerName(s *Session) string {
	ir := s.InitializeResult()
	if ir == nil || ir.ServerInfo == nil {
		return ""
	}
	if ir.ServerInfo.Version != "" {
		return ir.ServerInfo.Name + " " + ir.ServerInfo.Version
	}
	return ir.ServerInfo.Name
}
