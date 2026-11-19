package secrets

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/adriantr/mcp2cli/internal/store"
)

func testResolver() *Resolver {
	mem := store.NewMemory()
	_ = mem.Set(store.SecretKey("tok"), "", []byte("s3cret"))
	env := map[string]string{"HOME_X": "/h", "EMPTY": ""}
	return &Resolver{
		Store:  func() (store.Store, error) { return mem, nil },
		Lookup: func(k string) (string, bool) { v, ok := env[k]; return v, ok },
		Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			if name == "op" {
				return []byte("op-value"), nil
			}
			if name == "sh" && args[1] == "fail" {
				return nil, errors.New("boom")
			}
			return []byte("cmd-out\n"), nil
		},
	}
}

func TestResolve(t *testing.T) {
	r := testResolver()
	ctx := context.Background()
	for in, want := range map[string]string{
		"plain":                       "plain",
		"keyring:tok":                 "s3cret",
		"Bearer ${keyring:tok}":       "Bearer s3cret",
		"op://Dev/item/field":         "op-value",
		"cmd:gcloud auth print-token": "cmd-out",
		"env:HOME_X":                  "/h",
		"${HOME_X}/bin":               "/h/bin",
		"${MISSING:-fallback}":        "fallback",
		"${EMPTY:-fallback}":          "fallback",
		"a ${cmd:x} b ${op://v/i/f}":  "a cmd-out b op-value",
	} {
		got, err := r.Resolve(ctx, in)
		if err != nil || got != want {
			t.Errorf("Resolve(%q) = %q, %v; want %q", in, got, err, want)
		}
	}
	for in, want := range map[string]string{
		"keyring:nope": "mcp2cli secret set nope",
		"${MISSING}":   "MISSING is not set",
		"cmd:fail":     "boom",
	} {
		if _, err := r.Resolve(ctx, in); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("Resolve(%q) err = %v, want %q", in, err, want)
		}
	}
}
