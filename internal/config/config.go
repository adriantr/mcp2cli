// Package config loads mcp2cli connector definitions.
//
// Two shapes are accepted, in YAML or JSON:
//
//	connectors:            # native
//	  github: {command: npx, args: [...], env: {...}}
//
//	mcpServers:            # Claude Desktop / Cursor format
//	  github: {command: npx, args: [...]}
package config

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"

	"gopkg.in/yaml.v3"
)

// Reserved names cannot be used as connector names because they are top-level commands.
var Reserved = map[string]bool{
	"list": true, "sync": true, "auth": true, "secret": true, "config": true,
	"completion": true, "help": true, "version": true, "__complete": true, "__completeNoDesc": true,
}

var validName = regexp.MustCompile(`^[a-zA-Z0-9][a-zA-Z0-9_.-]*$`)

type Config struct {
	Path       string
	Connectors map[string]*Connector
}

type Connector struct {
	Name string `yaml:"-" json:"-"`

	// stdio
	Command string            `yaml:"command,omitempty" json:"command,omitempty"`
	Args    []string          `yaml:"args,omitempty" json:"args,omitempty"`
	Env     map[string]string `yaml:"env,omitempty" json:"env,omitempty"`
	Cwd     string            `yaml:"cwd,omitempty" json:"cwd,omitempty"`

	// streamable HTTP
	URL     string            `yaml:"url,omitempty" json:"url,omitempty"`
	Headers map[string]string `yaml:"headers,omitempty" json:"headers,omitempty"`

	// Auth is a shorthand: "oauth" enables OAuth with default settings.
	Auth  string       `yaml:"auth,omitempty" json:"auth,omitempty"`
	OAuth *OAuthConfig `yaml:"oauth,omitempty" json:"oauth,omitempty"`

	// Type is accepted for compatibility with mcpServers configs ("stdio", "http", "streamable-http").
	Type string `yaml:"type,omitempty" json:"type,omitempty"`

	Disabled bool `yaml:"disabled,omitempty" json:"disabled,omitempty"`
	// Timeout for a single tool call, e.g. "60s". Defaults to 60s.
	Timeout string `yaml:"timeout,omitempty" json:"timeout,omitempty"`
}

type OAuthConfig struct {
	// Pre-registered client. When empty, Client ID Metadata Document or
	// Dynamic Client Registration is used.
	ClientID     string `yaml:"client_id,omitempty" json:"client_id,omitempty"`
	ClientSecret string `yaml:"client_secret,omitempty" json:"client_secret,omitempty"` // secret reference allowed
	// ClientMetadataURL is a Client ID Metadata Document URL (HTTPS, non-root).
	ClientMetadataURL string `yaml:"client_metadata_url,omitempty" json:"client_metadata_url,omitempty"`
	// Scopes overrides the scopes discovered from the server.
	Scopes []string `yaml:"scopes,omitempty" json:"scopes,omitempty"`
	// RedirectPort fixes the loopback callback port (needed for most pre-registered clients).
	// 0 picks a free port.
	RedirectPort int `yaml:"redirect_port,omitempty" json:"redirect_port,omitempty"`
}

func (c *Connector) IsHTTP() bool  { return c.URL != "" }
func (c *Connector) IsStdio() bool { return c.Command != "" }

func (c *Connector) Transport() string {
	if c.IsHTTP() {
		return "http"
	}
	return "stdio"
}

// UsesOAuth reports whether the connector authenticates with OAuth.
func (c *Connector) UsesOAuth() bool {
	return c.IsHTTP() && (c.OAuth != nil || strings.EqualFold(c.Auth, "oauth"))
}

// OAuthSettings returns the OAuth config, never nil for OAuth connectors.
func (c *Connector) OAuthSettings() *OAuthConfig {
	if c.OAuth != nil {
		return c.OAuth
	}
	return &OAuthConfig{}
}

// Hash identifies the connector definition. It changes when anything that
// could change the tool list changes, and is used to invalidate caches.
func (c *Connector) Hash() string {
	b, _ := json.Marshal(c)
	sum := sha256.Sum256(b)
	return hex.EncodeToString(sum[:8])
}

// URLHash identifies the server a credential belongs to.
func (c *Connector) URLHash() string {
	sum := sha256.Sum256([]byte(c.URL))
	return hex.EncodeToString(sum[:4])
}

type fileShape struct {
	Connectors map[string]*Connector `yaml:"connectors" json:"connectors"`
	MCPServers map[string]*Connector `yaml:"mcpServers" json:"mcpServers"`
}

// DefaultPath returns the config path: $MCP2CLI_CONFIG, else
// $XDG_CONFIG_HOME/mcp2cli/config.yaml, else ~/.config/mcp2cli/config.yaml.
func DefaultPath() string {
	if p := os.Getenv("MCP2CLI_CONFIG"); p != "" {
		return p
	}
	return filepath.Join(Dir(), "config.yaml")
}

// Dir is the mcp2cli config directory.
func Dir() string {
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return filepath.Join(d, "mcp2cli")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".config", "mcp2cli")
}

// CacheDir is the mcp2cli cache directory.
func CacheDir() string {
	if d := os.Getenv("MCP2CLI_CACHE_DIR"); d != "" {
		return d
	}
	if d := os.Getenv("XDG_CACHE_HOME"); d != "" {
		return filepath.Join(d, "mcp2cli")
	}
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".cache", "mcp2cli")
}

// Load reads the config at path. A missing file yields an empty config.
func Load(path string) (*Config, error) {
	cfg := &Config{Path: path, Connectors: map[string]*Connector{}}
	data, err := os.ReadFile(path) //nolint:gosec // G304: the user chooses the config path
	if errors.Is(err, os.ErrNotExist) {
		return cfg, nil
	}
	if err != nil {
		return nil, err
	}
	return Parse(path, data)
}

// Parse parses config bytes. JSON is valid YAML, so one decoder handles both.
func Parse(path string, data []byte) (*Config, error) {
	var f fileShape
	if err := yaml.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	cfg := &Config{Path: path, Connectors: map[string]*Connector{}}
	for _, src := range []map[string]*Connector{f.MCPServers, f.Connectors} {
		for name, c := range src {
			if c == nil {
				c = &Connector{}
			}
			c.Name = name
			cfg.Connectors[name] = c // "connectors" wins over "mcpServers"
		}
	}
	for name, c := range cfg.Connectors {
		if err := validate(c); err != nil {
			return nil, fmt.Errorf("%s: connector %q: %w", path, name, err)
		}
	}
	return cfg, nil
}

func validate(c *Connector) error {
	if !validName.MatchString(c.Name) {
		return errors.New("name must match [a-zA-Z0-9][a-zA-Z0-9_.-]*")
	}
	if Reserved[c.Name] {
		return errors.New("name is reserved for a built-in command")
	}
	switch {
	case c.Command != "" && c.URL != "":
		return errors.New("set either command or url, not both")
	case c.Command == "" && c.URL == "":
		return errors.New("command or url is required")
	}
	if c.Auth != "" && !strings.EqualFold(c.Auth, "oauth") && !strings.EqualFold(c.Auth, "none") {
		return fmt.Errorf("auth must be \"oauth\" or \"none\", got %q", c.Auth)
	}
	if (c.OAuth != nil || strings.EqualFold(c.Auth, "oauth")) && c.URL == "" {
		return errors.New("oauth requires url")
	}
	if c.URL != "" && !strings.HasPrefix(c.URL, "https://") && !isLoopbackHTTP(c.URL) {
		return errors.New("url must be https (http is allowed only for localhost)")
	}
	return nil
}

func isLoopbackHTTP(u string) bool {
	for _, p := range []string{"http://localhost", "http://127.0.0.1", "http://[::1]"} {
		if strings.HasPrefix(u, p) {
			rest := u[len(p):]
			return rest == "" || rest[0] == ':' || rest[0] == '/'
		}
	}
	return false
}

// Names returns the enabled connector names, sorted.
func (c *Config) Names() []string {
	var out []string
	for n, conn := range c.Connectors {
		if !conn.Disabled {
			out = append(out, n)
		}
	}
	sort.Strings(out)
	return out
}

// Get returns an enabled connector.
func (c *Config) Get(name string) (*Connector, error) {
	conn, ok := c.Connectors[name]
	if !ok || conn.Disabled {
		return nil, fmt.Errorf("unknown connector %q (config: %s)", name, c.Path)
	}
	return conn, nil
}
