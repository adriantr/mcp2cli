// Package secrets resolves secret references in config values at call time.
//
// A value is either a whole-value reference:
//
//	keyring:NAME          stored with `mcp2cli secret set NAME`
//	op://vault/item/field 1Password, via `op read`
//	cmd:COMMAND           stdout of `sh -c COMMAND` (trimmed)
//	env:NAME              environment variable (error if unset)
//
// or a string with ${NAME} / ${NAME:-default} environment interpolation, in
// which ${keyring:NAME}, ${op://...} and ${cmd:...} are also resolved, e.g.
// "Bearer ${keyring:linear-token}". Resolved values are never cached or logged.
package secrets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"regexp"
	"strings"
	"time"

	"github.com/adriantr/mcp2cli/internal/store"
)

// Resolver resolves references. Lookup and Run are swappable for tests.
type Resolver struct {
	Store  func() (store.Store, error)
	Lookup func(string) (string, bool)
	Run    func(ctx context.Context, name string, args ...string) ([]byte, error)
}

func New() *Resolver {
	return &Resolver{Store: store.Default, Lookup: os.LookupEnv, Run: run}
}

func run(ctx context.Context, name string, args ...string) ([]byte, error) {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, name, args...) //nolint:gosec // G204: cmd: references run what the user configured
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		msg := strings.TrimSpace(stderr.String())
		if msg != "" {
			return nil, fmt.Errorf("%w: %s", err, msg)
		}
		return nil, err
	}
	return out, nil
}

var interp = regexp.MustCompile(`\$\{([^}]+)\}`)

// Resolve resolves one value.
func (r *Resolver) Resolve(ctx context.Context, v string) (string, error) {
	if out, ok, err := r.ref(ctx, v); ok {
		return out, err
	}
	var firstErr error
	out := interp.ReplaceAllStringFunc(v, func(m string) string {
		inner := m[2 : len(m)-1]
		if s, ok, err := r.ref(ctx, inner); ok {
			if err != nil && firstErr == nil {
				firstErr = err
			}
			return s
		}
		name, def, hasDef := strings.Cut(inner, ":-")
		if val, ok := r.Lookup(name); ok && val != "" {
			return val
		}
		if hasDef {
			return def
		}
		if firstErr == nil {
			firstErr = fmt.Errorf("environment variable %s is not set", name)
		}
		return ""
	})
	return out, firstErr
}

// ref handles whole-value reference schemes. ok is false if v is not a reference.
func (r *Resolver) ref(ctx context.Context, v string) (string, bool, error) {
	switch {
	case strings.HasPrefix(v, "keyring:"):
		name := strings.TrimPrefix(v, "keyring:")
		s, err := r.Store()
		if err != nil {
			return "", true, err
		}
		b, err := s.Get(store.SecretKey(name))
		if errors.Is(err, store.ErrNotFound) {
			return "", true, fmt.Errorf("secret %q not found; set it with `mcp2cli secret set %s`", name, name)
		}
		return string(b), true, err
	case strings.HasPrefix(v, "op://"):
		out, err := r.Run(ctx, "op", "read", "--no-newline", v)
		if err != nil {
			return "", true, fmt.Errorf("op read %s: %w", v, err)
		}
		return string(out), true, nil
	case strings.HasPrefix(v, "cmd:"):
		c := strings.TrimPrefix(v, "cmd:")
		out, err := r.Run(ctx, "sh", "-c", c)
		if err != nil {
			return "", true, fmt.Errorf("cmd %q: %w", c, err)
		}
		return strings.TrimRight(string(out), "\r\n"), true, nil
	case strings.HasPrefix(v, "env:"):
		name := strings.TrimPrefix(v, "env:")
		val, ok := r.Lookup(name)
		if !ok {
			return "", true, fmt.Errorf("environment variable %s is not set", name)
		}
		return val, true, nil
	}
	return "", false, nil
}

// ResolveMap resolves every value of m into a new map.
func (r *Resolver) ResolveMap(ctx context.Context, m map[string]string) (map[string]string, error) {
	out := make(map[string]string, len(m))
	for k, v := range m {
		s, err := r.Resolve(ctx, v)
		if err != nil {
			return nil, fmt.Errorf("%s: %w", k, err)
		}
		out[k] = s
	}
	return out, nil
}
