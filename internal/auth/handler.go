package auth

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"sync"

	"golang.org/x/oauth2"

	sdkauth "github.com/modelcontextprotocol/go-sdk/auth"

	"github.com/adriantr/mcp2cli/internal/config"
)

// RuntimeHandler is the OAuthHandler used for normal tool calls. It never
// opens a browser: it serves the stored token, and on a 401/403 it forces one
// refresh and lets the transport retry. If that fails the call fails with a
// hint to run `mcp2cli auth login`.
type RuntimeHandler struct {
	M         *Manager
	Connector *config.Connector

	mu      sync.Mutex
	current string
	tried   bool
}

var _ sdkauth.OAuthHandler = (*RuntimeHandler)(nil)

func (h *RuntimeHandler) TokenSource(ctx context.Context) (oauth2.TokenSource, error) {
	cr, err := h.M.Token(ctx, h.Connector, false, "")
	if err != nil {
		return nil, h.wrap(err)
	}
	h.mu.Lock()
	h.current = cr.AccessToken
	h.mu.Unlock()
	return &storeSource{h: h}, nil
}

func (h *RuntimeHandler) Authorize(ctx context.Context, _ *http.Request, resp *http.Response) error {
	if resp != nil {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 1<<16))
		_ = resp.Body.Close()
	}
	h.mu.Lock()
	if h.tried {
		h.mu.Unlock()
		return h.wrap(fmt.Errorf("server rejected the token (HTTP %d)", statusOf(resp)))
	}
	h.tried = true
	stale := h.current
	h.mu.Unlock()

	cr, err := h.M.Token(ctx, h.Connector, true, stale)
	if err != nil {
		return h.wrap(err)
	}
	h.mu.Lock()
	h.current = cr.AccessToken
	h.mu.Unlock()
	return nil
}

func (h *RuntimeHandler) wrap(err error) error {
	return fmt.Errorf("%s: %w (run `mcp2cli auth login %s`)", h.Connector.Name, err, h.Connector.Name)
}

func statusOf(r *http.Response) int {
	if r == nil {
		return 0
	}
	return r.StatusCode
}

// storeSource reads through the Manager on every request so a token
// refreshed mid-session (by this or another process) is picked up.
type storeSource struct{ h *RuntimeHandler }

func (s *storeSource) Token() (*oauth2.Token, error) {
	cr, err := s.h.M.Token(context.Background(), s.h.Connector, false, "")
	if err != nil {
		return nil, s.h.wrap(err)
	}
	s.h.mu.Lock()
	s.h.current = cr.AccessToken
	s.h.mu.Unlock()
	return &oauth2.Token{AccessToken: cr.AccessToken, TokenType: "Bearer", Expiry: cr.Expiry}, nil
}
