// Package store keeps secrets and OAuth credentials in the OS keychain.
//
// Backends: macOS Keychain, Windows Credential Manager, Secret Service,
// KWallet, pass, and an encrypted file fallback. Force one with
// MCP2CLI_KEYRING_BACKEND (keychain|wincred|secret-service|kwallet|pass|file).
// The file backend reads its password from MCP2CLI_KEYRING_PASSWORD, or
// prompts on a terminal.
package store

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"

	"github.com/99designs/keyring"
	"golang.org/x/term"

	"github.com/adriantr/mcp2cli/internal/config"
)

const service = "mcp2cli"

// ErrNotFound is returned when a key has no stored value.
var ErrNotFound = errors.New("not found")

// Store is a string key/value store for sensitive values.
type Store interface {
	Get(key string) ([]byte, error)
	Set(key, label string, value []byte) error
	Delete(key string) error
	Keys() ([]string, error)
}

var (
	defaultOnce  sync.Once
	defaultStore Store
	defaultErr   error
)

// Default opens the keyring once per process.
func Default() (Store, error) {
	defaultOnce.Do(func() { defaultStore, defaultErr = Open() })
	return defaultStore, defaultErr
}

// Open opens the keyring with backend selection from the environment.
func Open() (Store, error) {
	cfg := keyring.Config{
		ServiceName:              service,
		KeychainName:             "login",
		KeychainTrustApplication: true,
		KeychainSynchronizable:   false,
		LibSecretCollectionName:  "login",
		KWalletAppID:             service,
		KWalletFolder:            service,
		WinCredPrefix:            service,
		PassPrefix:               service,
		FileDir:                  filepath.Join(config.Dir(), "keyring"),
		FilePasswordFunc:         filePassword,
	}
	if b := os.Getenv("MCP2CLI_KEYRING_BACKEND"); b != "" {
		cfg.AllowedBackends = []keyring.BackendType{keyring.BackendType(b)}
	}
	ring, err := keyring.Open(cfg)
	if err != nil {
		return nil, fmt.Errorf("open keyring: %w", err)
	}
	return &ringStore{ring: ring}, nil
}

func filePassword(prompt string) (string, error) {
	if p, ok := os.LookupEnv("MCP2CLI_KEYRING_PASSWORD"); ok {
		return p, nil
	}
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return "", errors.New("file keyring needs MCP2CLI_KEYRING_PASSWORD when not on a terminal")
	}
	fmt.Fprintf(os.Stderr, "%s: ", prompt)
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Fprintln(os.Stderr)
	return string(b), err
}

type ringStore struct{ ring keyring.Keyring }

func (s *ringStore) Get(key string) ([]byte, error) {
	it, err := s.ring.Get(key)
	if errors.Is(err, keyring.ErrKeyNotFound) {
		return nil, ErrNotFound
	}
	if err != nil {
		return nil, err
	}
	return it.Data, nil
}

func (s *ringStore) Set(key, label string, value []byte) error {
	return s.ring.Set(keyring.Item{Key: key, Label: label, Data: value})
}

func (s *ringStore) Delete(key string) error {
	err := s.ring.Remove(key)
	if errors.Is(err, keyring.ErrKeyNotFound) || os.IsNotExist(err) {
		return ErrNotFound
	}
	return err
}

func (s *ringStore) Keys() ([]string, error) {
	keys, err := s.ring.Keys()
	sort.Strings(keys)
	return keys, err
}

// Key prefixes keep secrets and OAuth credentials apart in one keyring.
const (
	secretPrefix = "secret:"
	oauthPrefix  = "oauth:"
)

// SecretKey is the keyring key for a user secret.
func SecretKey(name string) string { return secretPrefix + name }

// OAuthKey is the keyring key for a connector's OAuth credentials. The URL
// hash means credentials are never sent to a server they were not issued for.
func OAuthKey(connector, urlHash string) string {
	return oauthPrefix + connector + ":" + urlHash
}

// SecretNames lists stored user secrets.
func SecretNames(s Store) ([]string, error) {
	keys, err := s.Keys()
	if err != nil {
		return nil, err
	}
	var out []string
	for _, k := range keys {
		if name, ok := strings.CutPrefix(k, secretPrefix); ok {
			out = append(out, name)
		}
	}
	return out, nil
}

// Memory is an in-memory Store for tests.
type Memory struct {
	mu sync.Mutex
	m  map[string][]byte
}

func NewMemory() *Memory { return &Memory{m: map[string][]byte{}} }

func (m *Memory) Get(key string) ([]byte, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	v, ok := m.m[key]
	if !ok {
		return nil, ErrNotFound
	}
	return append([]byte(nil), v...), nil
}

func (m *Memory) Set(key, _ string, value []byte) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.m[key] = append([]byte(nil), value...)
	return nil
}

func (m *Memory) Delete(key string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	if _, ok := m.m[key]; !ok {
		return ErrNotFound
	}
	delete(m.m, key)
	return nil
}

func (m *Memory) Keys() ([]string, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	var out []string
	for k := range m.m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out, nil
}
