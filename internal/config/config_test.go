package config

import (
	"strings"
	"testing"
)

func TestParseNativeAndMCPServers(t *testing.T) {
	cfg, err := Parse("t.yaml", []byte(`
mcpServers:
  github: {command: npx, args: ["-y", "srv"]}
  dup: {command: old}
connectors:
  linear: {url: "https://mcp.linear.app/mcp", auth: oauth}
  dup: {command: new}
  off: {command: x, disabled: true}
`))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(cfg.Names(), ","); got != "dup,github,linear" {
		t.Errorf("names = %s", got)
	}
	if cfg.Connectors["dup"].Command != "new" {
		t.Error("connectors must override mcpServers")
	}
	if !cfg.Connectors["linear"].UsesOAuth() {
		t.Error("auth: oauth not detected")
	}
	if _, err := cfg.Get("off"); err == nil {
		t.Error("disabled connector must not resolve")
	}
}

func TestParseJSON(t *testing.T) {
	cfg, err := Parse("t.json", []byte(`{"mcpServers":{"fs":{"command":"npx","args":["a"],"env":{"K":"V"}}}}`))
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Connectors["fs"].Env["K"] != "V" {
		t.Error("env not parsed")
	}
}

func TestValidate(t *testing.T) {
	for yaml, want := range map[string]string{
		`connectors: {list: {command: x}}`:                 "reserved",
		`connectors: {a: {}}`:                              "command or url is required",
		`connectors: {a: {command: x, url: "https://x"}}`:  "not both",
		`connectors: {a: {url: "http://example.com"}}`:     "must be https",
		`connectors: {a: {command: x, auth: oauth}}`:       "oauth requires url",
		`connectors: {"-a": {command: x}}`:                 "name must match",
		`connectors: {a: {url: "https://x", auth: basic}}`: "auth must be",
	} {
		_, err := Parse("t", []byte(yaml))
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: got %v, want %q", yaml, err, want)
		}
	}
	if _, err := Parse("t", []byte(`connectors: {a: {url: "http://127.0.0.1:8080/mcp"}}`)); err != nil {
		t.Errorf("loopback http must be allowed: %v", err)
	}
}

func TestHashChangesWithDefinition(t *testing.T) {
	a := &Connector{Name: "a", Command: "x"}
	b := &Connector{Name: "a", Command: "x", Args: []string{"y"}}
	if a.Hash() == b.Hash() {
		t.Error("hash must change when args change")
	}
}
