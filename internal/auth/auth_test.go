package auth_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/adriantr/mcp2cli/internal/auth"
	"github.com/adriantr/mcp2cli/internal/config"
	"github.com/adriantr/mcp2cli/internal/conn"
	"github.com/adriantr/mcp2cli/internal/secrets"
	"github.com/adriantr/mcp2cli/internal/store"
)

// fakeOAuth is an authorization server plus an MCP server protected by it.
type fakeOAuth struct {
	t   *testing.T
	srv *httptest.Server

	mu            sync.Mutex
	n             int
	access        map[string]bool
	refresh       string
	refreshCalls  int
	lastResource  string
	registrations int
}

func newFake(t *testing.T) *fakeOAuth {
	f := &fakeOAuth{t: t, access: map[string]bool{}}
	mcpSrv := mcp.NewServer(&mcp.Implementation{Name: "protected", Version: "1"}, nil)
	mcp.AddTool(mcpSrv, &mcp.Tool{Name: "whoami"}, func(context.Context, *mcp.CallToolRequest, struct{}) (*mcp.CallToolResult, any, error) {
		return &mcp.CallToolResult{Content: []mcp.Content{&mcp.TextContent{Text: "you"}}}, nil, nil
	})
	mcpHandler := mcp.NewStreamableHTTPHandler(func(*http.Request) *mcp.Server { return mcpSrv }, nil)

	mux := http.NewServeMux()
	f.srv = httptest.NewServer(mux)
	base := f.srv.URL
	writeJSON := func(w http.ResponseWriter, v any) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(v)
	}
	mux.HandleFunc("/mcp", func(w http.ResponseWriter, r *http.Request) {
		tok := strings.TrimPrefix(r.Header.Get("Authorization"), "Bearer ")
		f.mu.Lock()
		ok := f.access[tok]
		f.mu.Unlock()
		if !ok {
			w.Header().Set("WWW-Authenticate", fmt.Sprintf(`Bearer resource_metadata="%s/.well-known/oauth-protected-resource/mcp"`, base))
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		mcpHandler.ServeHTTP(w, r)
	})
	mux.HandleFunc("/.well-known/oauth-protected-resource/mcp", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{"resource": base + "/mcp", "authorization_servers": []string{base}, "scopes_supported": []string{"read"}})
	})
	mux.HandleFunc("/.well-known/oauth-authorization-server", func(w http.ResponseWriter, r *http.Request) {
		writeJSON(w, map[string]any{
			"issuer":                                base,
			"authorization_endpoint":                base + "/authorize",
			"token_endpoint":                        base + "/token",
			"registration_endpoint":                 base + "/register",
			"response_types_supported":              []string{"code"},
			"grant_types_supported":                 []string{"authorization_code", "refresh_token"},
			"code_challenge_methods_supported":      []string{"S256"},
			"token_endpoint_auth_methods_supported": []string{"none"},
		})
	})
	mux.HandleFunc("/register", func(w http.ResponseWriter, r *http.Request) {
		var meta map[string]any
		_ = json.NewDecoder(r.Body).Decode(&meta)
		f.mu.Lock()
		f.registrations++
		f.mu.Unlock()
		w.WriteHeader(http.StatusCreated)
		writeJSON(w, map[string]any{"client_id": "cid", "redirect_uris": meta["redirect_uris"]})
	})
	mux.HandleFunc("/authorize", func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("code_challenge_method") != "S256" || q.Get("code_challenge") == "" {
			http.Error(w, "pkce required", http.StatusBadRequest)
			return
		}
		if q.Get("resource") != base+"/mcp" {
			http.Error(w, "bad resource "+q.Get("resource"), http.StatusBadRequest)
			return
		}
		u, _ := url.Parse(q.Get("redirect_uri"))
		v := url.Values{"code": {"code1"}, "state": {q.Get("state")}}
		u.RawQuery = v.Encode()
		http.Redirect(w, r, u.String(), http.StatusFound)
	})
	mux.HandleFunc("/token", func(w http.ResponseWriter, r *http.Request) {
		_ = r.ParseForm()
		f.mu.Lock()
		defer f.mu.Unlock()
		switch r.Form.Get("grant_type") {
		case "authorization_code":
			if r.Form.Get("code") != "code1" || r.Form.Get("code_verifier") == "" {
				w.WriteHeader(http.StatusBadRequest)
				writeJSON(w, map[string]string{"error": "invalid_grant"})
				return
			}
		case "refresh_token":
			f.refreshCalls++
			f.lastResource = r.Form.Get("resource")
			if r.Form.Get("refresh_token") != f.refresh {
				w.WriteHeader(http.StatusBadRequest)
				writeJSON(w, map[string]string{"error": "invalid_grant", "error_description": "refresh token reused"})
				return
			}
		}
		f.n++
		at, rt := fmt.Sprintf("at%d", f.n), fmt.Sprintf("rt%d", f.n)
		f.access[at] = true
		f.refresh = rt // rotation: the previous refresh token is now invalid
		writeJSON(w, map[string]any{"access_token": at, "token_type": "Bearer", "refresh_token": rt, "expires_in": 3600, "scope": "read"})
	})
	t.Cleanup(f.srv.Close)
	return f
}

func (f *fakeOAuth) revokeAll() {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.access = map[string]bool{}
}

func setup(t *testing.T) (*fakeOAuth, *config.Connector, *auth.Manager) {
	f := newFake(t)
	c := &config.Connector{Name: "prot", URL: f.srv.URL + "/mcp", Auth: "oauth"}
	mem := store.NewMemory()
	m := &auth.Manager{
		Store:   func() (store.Store, error) { return mem, nil },
		LockDir: t.TempDir(),
		HTTP:    f.srv.Client(),
		Now:     time.Now,
	}
	return f, c, m
}

func login(t *testing.T, c *config.Connector, m *auth.Manager) {
	t.Helper()
	ctx := context.Background()
	h, cleanup, err := m.Login(ctx, c, auth.LoginOptions{
		Out:      io.Discard,
		Resolver: secrets.New(),
		Version:  "test",
		Timeout:  10 * time.Second,
		OpenURL: func(u string) error { // play the browser: follow redirects to the callback
			go func() {
				resp, err := http.Get(u)
				if err == nil {
					resp.Body.Close()
				}
			}()
			return nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	defer cleanup()
	s, err := conn.Connect(ctx, c, conn.Options{Version: "test", Resolver: secrets.New(), Auth: m, OAuthHandler: h})
	if err != nil {
		t.Fatal(err)
	}
	s.Close()
}

func TestLoginStoresCredentials(t *testing.T) {
	f, c, m := setup(t)
	login(t, c, m)
	cr, err := m.Load(c)
	if err != nil {
		t.Fatal(err)
	}
	if cr.AccessToken != "at1" || cr.RefreshToken != "rt1" || cr.ClientID != "cid" {
		t.Errorf("unexpected creds: %+v", cr)
	}
	if cr.Resource != f.srv.URL+"/mcp" {
		t.Errorf("resource = %q", cr.Resource)
	}
	if f.registrations != 1 {
		t.Errorf("registrations = %d", f.registrations)
	}
}

func TestRuntimeCallAndRefreshOn401(t *testing.T) {
	f, c, m := setup(t)
	login(t, c, m)
	ctx := context.Background()
	opts := conn.Options{Version: "test", Resolver: secrets.New(), Auth: m}

	call := func() {
		t.Helper()
		s, err := conn.Connect(ctx, c, opts)
		if err != nil {
			t.Fatal(err)
		}
		defer s.Close()
		res, err := s.CallTool(ctx, &mcp.CallToolParams{Name: "whoami"})
		if err != nil {
			t.Fatal(err)
		}
		if got := res.Content[0].(*mcp.TextContent).Text; got != "you" {
			t.Fatalf("got %q", got)
		}
	}
	call()
	if f.refreshCalls != 0 {
		t.Fatalf("valid token must not be refreshed, got %d refreshes", f.refreshCalls)
	}

	f.revokeAll() // server-side revocation: next request gets 401
	call()
	if f.refreshCalls != 1 {
		t.Fatalf("expected one refresh after 401, got %d", f.refreshCalls)
	}
	if f.lastResource != f.srv.URL+"/mcp" {
		t.Errorf("refresh must send RFC 8707 resource, got %q", f.lastResource)
	}
	cr, _ := m.Load(c)
	if cr.RefreshToken != "rt2" {
		t.Errorf("rotated refresh token not stored: %q", cr.RefreshToken)
	}
}

func TestRefreshOnExpiry(t *testing.T) {
	f, c, m := setup(t)
	login(t, c, m)
	cr, _ := m.Load(c)
	cr.Expiry = time.Now().Add(10 * time.Second) // inside the refresh skew
	_ = m.Save(c, cr)
	got, err := m.Token(context.Background(), c, false, "")
	if err != nil {
		t.Fatal(err)
	}
	if got.AccessToken != "at2" || f.refreshCalls != 1 {
		t.Errorf("expected proactive refresh, got %s after %d calls", got.AccessToken, f.refreshCalls)
	}
}

// Parallel invocations that all see the same rejected token must refresh
// once; otherwise refresh-token rotation would log out all but one.
func TestConcurrentRefreshRefreshesOnce(t *testing.T) {
	f, c, m := setup(t)
	login(t, c, m)
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			cr, err := m.Token(context.Background(), c, true, "at1")
			if err == nil && cr.AccessToken != "at2" {
				err = fmt.Errorf("got %s", cr.AccessToken)
			}
			errs <- err
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Error(err)
		}
	}
	if f.refreshCalls != 1 {
		t.Errorf("refresh calls = %d, want 1", f.refreshCalls)
	}
}

func TestNotLoggedInHint(t *testing.T) {
	_, c, m := setup(t)
	_, err := conn.Connect(context.Background(), c, conn.Options{Version: "test", Resolver: secrets.New(), Auth: m})
	if err == nil || !strings.Contains(err.Error(), "mcp2cli auth login prot") {
		t.Fatalf("want login hint, got %v", err)
	}
}

func TestCredentialsBoundToURL(t *testing.T) {
	_, c, m := setup(t)
	login(t, c, m)
	other := *c
	other.URL = c.URL + "/other"
	if _, err := m.Load(&other); !errors.Is(err, auth.ErrNotLoggedIn) {
		t.Fatalf("credentials must not be used for a different URL, got %v", err)
	}
}
