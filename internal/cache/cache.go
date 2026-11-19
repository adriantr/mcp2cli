// Package cache stores each connector's tool list on disk so that --help and
// shell completion work without starting the server.
package cache

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"

	"github.com/adriantr/mcp2cli/internal/config"
)

// DefaultTTL is how long a tool list is trusted before refreshing.
const DefaultTTL = 24 * time.Hour

type Entry struct {
	ConnectorHash string      `json:"connectorHash"`
	FetchedAt     time.Time   `json:"fetchedAt"`
	Server        string      `json:"server,omitempty"`
	Tools         []*mcp.Tool `json:"tools"`
}

func Dir() string { return filepath.Join(config.CacheDir(), "tools") }

func path(connector string) string { return filepath.Join(Dir(), connector+".json") }

// Load returns the cached entry, or nil if there is none or it belongs to a
// different connector definition.
func Load(c *config.Connector) *Entry {
	b, err := os.ReadFile(path(c.Name))
	if err != nil {
		return nil
	}
	var e Entry
	if json.Unmarshal(b, &e) != nil || e.ConnectorHash != c.Hash() {
		return nil
	}
	return &e
}

// Fresh reports whether e is younger than ttl.
func (e *Entry) Fresh(ttl time.Duration) bool {
	return e != nil && time.Since(e.FetchedAt) < ttl
}

// Save writes the entry atomically.
func Save(c *config.Connector, server string, tools []*mcp.Tool) (*Entry, error) {
	e := &Entry{ConnectorHash: c.Hash(), FetchedAt: time.Now().UTC(), Server: server, Tools: tools}
	b, err := json.MarshalIndent(e, "", "  ")
	if err != nil {
		return nil, err
	}
	if err := os.MkdirAll(Dir(), 0o700); err != nil {
		return nil, err
	}
	tmp, err := os.CreateTemp(Dir(), c.Name+".*.tmp")
	if err != nil {
		return nil, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		_ = tmp.Close()
		return nil, err
	}
	if err := tmp.Close(); err != nil {
		return nil, err
	}
	return e, os.Rename(tmp.Name(), path(c.Name))
}

// Invalidate removes the cached entry.
func Invalidate(connector string) error {
	err := os.Remove(path(connector))
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	return err
}
