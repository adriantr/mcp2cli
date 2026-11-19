// Package auth implements OAuth for HTTP connectors: an interactive login
// (`mcp2cli auth login`) and a non-interactive runtime handler that only
// reads stored tokens and refreshes them.
package auth

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gofrs/flock"
	"golang.org/x/oauth2"

	"github.com/adriantr/mcp2cli/internal/config"
	"github.com/adriantr/mcp2cli/internal/nettls"
	"github.com/adriantr/mcp2cli/internal/store"
)

// Creds is everything needed to use and refresh a token without a browser.
type Creds struct {
	ServerURL    string    `json:"server_url"`
	Resource     string    `json:"resource,omitempty"` // RFC 8707 resource the token is bound to
	ClientID     string    `json:"client_id"`
	ClientSecret string    `json:"client_secret,omitempty"`
	AuthURL      string    `json:"auth_url,omitempty"`
	TokenURL     string    `json:"token_url"`
	AuthStyle    int       `json:"auth_style,omitempty"` // oauth2.AuthStyle
	Scopes       []string  `json:"scopes,omitempty"`
	AccessToken  string    `json:"access_token"`
	TokenType    string    `json:"token_type,omitempty"`
	RefreshToken string    `json:"refresh_token,omitempty"`
	Expiry       time.Time `json:"expiry,omitzero"`
	ObtainedAt   time.Time `json:"obtained_at"`
}

// ErrNotLoggedIn means there are no stored credentials for a connector.
var ErrNotLoggedIn = errors.New("not logged in")

// refreshSkew refreshes tokens shortly before they expire.
const refreshSkew = 60 * time.Second

// Manager loads, saves and refreshes credentials.
type Manager struct {
	Store   func() (store.Store, error)
	LockDir string
	HTTP    *http.Client
	Now     func() time.Time
}

func NewManager() *Manager {
	return &Manager{
		Store:   store.Default,
		LockDir: filepath.Join(config.CacheDir(), "locks"),
		HTTP:    &http.Client{Timeout: 30 * time.Second, Transport: nettls.Transport()},
		Now:     time.Now,
	}
}

func key(c *config.Connector) string { return store.OAuthKey(c.Name, c.URLHash()) }

func (m *Manager) Load(c *config.Connector) (*Creds, error) {
	s, err := m.Store()
	if err != nil {
		return nil, err
	}
	b, err := s.Get(key(c))
	if errors.Is(err, store.ErrNotFound) {
		return nil, ErrNotLoggedIn
	}
	if err != nil {
		return nil, err
	}
	var cr Creds
	if err := json.Unmarshal(b, &cr); err != nil {
		return nil, fmt.Errorf("stored credentials for %s are corrupt: %w", c.Name, err)
	}
	if cr.ServerURL != c.URL { // defence in depth; the key already includes the URL hash
		return nil, ErrNotLoggedIn
	}
	// Normalize scopes stored by older versions as one comma-joined string.
	cr.Scopes = splitScopes(strings.Join(cr.Scopes, " "))
	return &cr, nil
}

func (m *Manager) Save(c *config.Connector, cr *Creds) error {
	s, err := m.Store()
	if err != nil {
		return err
	}
	b, err := json.Marshal(cr) //nolint:gosec // G117: serialized only into the OS keychain
	if err != nil {
		return err
	}
	return s.Set(key(c), "mcp2cli OAuth: "+c.Name, b)
}

func (m *Manager) Delete(c *config.Connector) error {
	s, err := m.Store()
	if err != nil {
		return err
	}
	return s.Delete(key(c))
}

// lock takes a cross-process lock for one connector's credentials.
func (m *Manager) lock(c *config.Connector) (func(), error) {
	if err := os.MkdirAll(m.LockDir, 0o700); err != nil {
		return nil, err
	}
	l := flock.New(filepath.Join(m.LockDir, c.Name+"-"+c.URLHash()+".lock"))
	if err := l.Lock(); err != nil {
		return nil, err
	}
	return func() { _ = l.Unlock() }, nil
}

// Token returns a valid access token, refreshing it if it is about to expire
// or if force is set. Refresh happens under a file lock and re-reads the
// store after acquiring it, so parallel invocations never race on a rotating
// refresh token: the first one refreshes, the rest reuse its result.
func (m *Manager) Token(ctx context.Context, c *config.Connector, force bool, stale string) (*Creds, error) {
	unlock, err := m.lock(c)
	if err != nil {
		return nil, err
	}
	defer unlock()

	cr, err := m.Load(c)
	if err != nil {
		return nil, err
	}
	// Another process already replaced the token the caller saw fail.
	if force && stale != "" && cr.AccessToken != stale {
		return cr, nil
	}
	if !force && (cr.Expiry.IsZero() || cr.Expiry.After(m.Now().Add(refreshSkew))) {
		return cr, nil
	}
	if cr.RefreshToken == "" {
		return nil, fmt.Errorf("%s: token expired and no refresh token: %w", c.Name, ErrNotLoggedIn)
	}
	if err := m.refresh(ctx, cr); err != nil {
		return nil, fmt.Errorf("%s: refresh failed: %w", c.Name, err)
	}
	if err := m.Save(c, cr); err != nil {
		return nil, fmt.Errorf("%s: save refreshed token: %w", c.Name, err)
	}
	return cr, nil
}

// refresh performs the refresh_token grant. It is done by hand rather than
// with oauth2.TokenSource so the RFC 8707 resource parameter is sent, as the
// MCP authorization spec requires on every token request.
func (m *Manager) refresh(ctx context.Context, cr *Creds) error {
	form := url.Values{
		"grant_type":    {"refresh_token"},
		"refresh_token": {cr.RefreshToken},
	}
	if cr.Resource != "" {
		form.Set("resource", cr.Resource)
	}
	basic := cr.ClientSecret != "" && oauth2.AuthStyle(cr.AuthStyle) != oauth2.AuthStyleInParams
	if !basic {
		form.Set("client_id", cr.ClientID)
		if cr.ClientSecret != "" {
			form.Set("client_secret", cr.ClientSecret)
		}
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, cr.TokenURL, strings.NewReader(form.Encode()))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	req.Header.Set("Accept", "application/json")
	if basic {
		req.SetBasicAuth(url.QueryEscape(cr.ClientID), url.QueryEscape(cr.ClientSecret))
	}
	resp, err := m.HTTP.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	var tr struct {
		AccessToken  string      `json:"access_token"`
		TokenType    string      `json:"token_type"`
		RefreshToken string      `json:"refresh_token"`
		ExpiresIn    json.Number `json:"expires_in"`
		Scope        string      `json:"scope"`
		Error        string      `json:"error"`
		ErrorDesc    string      `json:"error_description"`
	}
	if err := json.Unmarshal(body, &tr); err != nil {
		return fmt.Errorf("token endpoint returned %s", resp.Status)
	}
	if resp.StatusCode != http.StatusOK || tr.Error != "" || tr.AccessToken == "" {
		if tr.Error != "" {
			msg := tr.Error
			if tr.ErrorDesc != "" {
				msg += ": " + tr.ErrorDesc
			}
			return errors.New(msg)
		}
		return fmt.Errorf("token endpoint returned %s", resp.Status)
	}
	now := m.Now()
	cr.AccessToken = tr.AccessToken
	if tr.TokenType != "" {
		cr.TokenType = tr.TokenType
	}
	if tr.RefreshToken != "" { // rotated
		cr.RefreshToken = tr.RefreshToken
	}
	cr.Expiry = time.Time{}
	if n, err := tr.ExpiresIn.Int64(); err == nil && n > 0 {
		cr.Expiry = now.Add(time.Duration(n) * time.Second)
	}
	if tr.Scope != "" {
		cr.Scopes = splitScopes(tr.Scope)
	}
	cr.ObtainedAt = now
	return nil
}

// splitScopes splits an OAuth scope string. RFC 6749 uses spaces; Slack
// uses commas.
func splitScopes(s string) []string {
	return strings.FieldsFunc(s, func(r rune) bool { return r == ',' || r == ' ' || r == '\t' || r == '\n' })
}
