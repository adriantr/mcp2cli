package cli

import (
	"bytes"
	"context"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/adriantr/mcp2cli/internal/auth"
	"github.com/adriantr/mcp2cli/internal/secrets"
	"github.com/adriantr/mcp2cli/internal/store"
)

var testServerBin string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "mcp2cli-e2e")
	if err != nil {
		panic(err)
	}
	testServerBin = filepath.Join(dir, "testserver")
	out, err := exec.Command("go", "build", "-o", testServerBin, "../testserver").CombinedOutput()
	if err != nil {
		panic(fmt.Sprintf("build testserver: %v\n%s", err, out))
	}
	code := m.Run()
	os.RemoveAll(dir)
	os.Exit(code)
}

type env struct {
	t      *testing.T
	config string
	mem    *store.Memory
}

func newEnv(t *testing.T, yaml string) *env {
	t.Helper()
	dir := t.TempDir()
	t.Setenv("MCP2CLI_CACHE_DIR", filepath.Join(dir, "cache"))
	cfg := filepath.Join(dir, "config.yaml")
	if err := os.WriteFile(cfg, []byte(yaml), 0o600); err != nil {
		t.Fatal(err)
	}
	t.Setenv("MCP2CLI_CONFIG", cfg)
	return &env{t: t, config: cfg, mem: store.NewMemory()}
}

func (e *env) run(stdin string, args ...string) (stdout, stderr string, code int) {
	e.t.Helper()
	var out, errb bytes.Buffer
	r := secrets.New()
	r.Store = func() (store.Store, error) { return e.mem, nil }
	m := auth.NewManager()
	m.Store = r.Store
	a := &App{Version: "test", Stdin: strings.NewReader(stdin), Stdout: &out, Stderr: &errb, Resolver: r, Auth: m, Store: r.Store}
	code = a.Run(context.Background(), args)
	return out.String(), errb.String(), code
}

func (e *env) ok(args ...string) string {
	e.t.Helper()
	out, errs, code := e.run("", args...)
	if code != 0 {
		e.t.Fatalf("%v: exit %d\nstdout: %s\nstderr: %s", args, code, out, errs)
	}
	return out
}

func stdioConfig(extra string) string {
	return fmt.Sprintf(`connectors:
  test:
    command: %s
    env:
      FROM_KEYRING: keyring:demo
      FROM_ENV: "x-${E2E_VAR:-default}"
%s`, testServerBin, extra)
}

func TestStdioEndToEnd(t *testing.T) {
	e := newEnv(t, stdioConfig(""))
	_ = e.mem.Set(store.SecretKey("demo"), "", []byte("kr-value"))

	if out := e.ok("test", "echo", "--message", "hey", "--repeat", "2", "--upper", "--tags", "a", "--tags", "b"); out != "HEYHEY [a,b]\n" {
		t.Errorf("echo = %q", out)
	}
	if out := e.ok("test", "add-numbers", "--a", "2", "--b", "3.5", "-o", "json"); !strings.Contains(out, `"sum": 5.5`) {
		t.Errorf("add-numbers json = %q", out)
	}
	if out := e.ok("test", "get_env", "--name", "FROM_KEYRING"); out != "kr-value\n" {
		t.Errorf("keyring env = %q", out)
	}
	if out := e.ok("test", "get_env", "--name", "FROM_ENV"); out != "x-default\n" {
		t.Errorf("interpolated env = %q", out)
	}
	if out, _, code := e.run(`{"message":"in"}`, "test", "echo", "--json", "-", "--repeat", "3"); code != 0 || out != "ininin\n" {
		t.Errorf("--json stdin: %q exit %d", out, code)
	}
}

func TestToolErrorsAndUsage(t *testing.T) {
	e := newEnv(t, stdioConfig(""))
	_ = e.mem.Set(store.SecretKey("demo"), "", []byte("v"))

	_, errs, code := e.run("", "test", "fail")
	if code != 1 || !strings.Contains(errs, "always fails") {
		t.Errorf("tool error: exit %d stderr %q", code, errs)
	}
	_, errs, code = e.run("", "test", "echo")
	if code != 1 || !strings.Contains(errs, "missing required: --message") {
		t.Errorf("missing required: exit %d stderr %q", code, errs)
	}
	_, errs, code = e.run("", "test", "echo", "--message", "x", "--repeat", "many")
	if code != 1 || !strings.Contains(errs, "not an integer") {
		t.Errorf("bad int: exit %d stderr %q", code, errs)
	}
}

func TestMissingSecretFailsClearly(t *testing.T) {
	e := newEnv(t, stdioConfig(""))
	_, errs, code := e.run("", "test", "echo", "--message", "x")
	if code == 0 || !strings.Contains(errs, "mcp2cli secret set demo") {
		t.Errorf("exit %d stderr %q", code, errs)
	}
}

func TestHelpListsConnectorsAndTools(t *testing.T) {
	e := newEnv(t, stdioConfig(`  other:
    url: https://example.invalid/mcp
    auth: oauth
`))
	_ = e.mem.Set(store.SecretKey("demo"), "", []byte("v"))
	root := e.ok("--help")
	for _, want := range []string{"Connectors:", "test", "other", "https://example.invalid/mcp (oauth)"} {
		if !strings.Contains(root, want) {
			t.Errorf("root help missing %q:\n%s", want, root)
		}
	}
	conn := e.ok("test", "--help")
	for _, want := range []string{"add_numbers", "echo", "fail", "get_env"} {
		if !strings.Contains(conn, want) {
			t.Errorf("connector help missing %q:\n%s", want, conn)
		}
	}
	tool := e.ok("test", "echo", "--help")
	for _, want := range []string{"--message string", "(required)", "--repeat int", "--tags stringArray", "--upper"} {
		if !strings.Contains(tool, want) {
			t.Errorf("tool help missing %q:\n%s", want, tool)
		}
	}
	list := e.ok("list")
	if !strings.Contains(list, "oauth: not logged in") || !strings.Contains(list, "test       stdio      4") {
		t.Errorf("list:\n%s", list)
	}
}

func TestHelpUsesCacheWithoutServer(t *testing.T) {
	e := newEnv(t, stdioConfig(""))
	_ = e.mem.Set(store.SecretKey("demo"), "", []byte("v"))
	e.ok("sync", "test")
	// Make the server unstartable: help must still work from the cache.
	e.mem.Delete(store.SecretKey("demo"))
	if out := e.ok("test", "--help"); !strings.Contains(out, "echo") {
		t.Errorf("help from cache:\n%s", out)
	}
}

func TestCompletion(t *testing.T) {
	e := newEnv(t, stdioConfig(""))
	_ = e.mem.Set(store.SecretKey("demo"), "", []byte("v"))
	out := e.ok("__complete", "test", "")
	for _, want := range []string{"echo", "add_numbers"} {
		if !strings.Contains(out, want) {
			t.Errorf("completion missing %q:\n%s", want, out)
		}
	}
	out = e.ok("__complete", "test", "echo", "--")
	if !strings.Contains(out, "--message") {
		t.Errorf("flag completion:\n%s", out)
	}
}

func freePort(t *testing.T) int {
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer l.Close()
	return l.Addr().(*net.TCPAddr).Port
}

func TestHTTPWithHeaderSecret(t *testing.T) {
	port := freePort(t)
	srv := exec.Command(testServerBin, "-http", fmt.Sprintf("127.0.0.1:%d", port), "-token", "tok123")
	if err := srv.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = srv.Process.Kill(); _ = srv.Wait() })
	for i := 0; i < 50; i++ {
		if c, err := net.Dial("tcp", fmt.Sprintf("127.0.0.1:%d", port)); err == nil {
			c.Close()
			break
		}
		time.Sleep(50 * time.Millisecond)
	}
	e := newEnv(t, fmt.Sprintf(`connectors:
  web:
    url: http://127.0.0.1:%d/mcp
    headers:
      Authorization: "Bearer ${keyring:web-token}"
`, port))
	_, _, code := e.run("tok123\n", "secret", "set", "web-token")
	if code != 0 {
		t.Fatal("secret set failed")
	}
	if out := e.ok("web", "echo", "--message", "over http"); out != "over http\n" {
		t.Errorf("http echo = %q", out)
	}
	if names := e.ok("secret", "ls"); names != "web-token\n" {
		t.Errorf("secret ls = %q", names)
	}
	_ = e.mem.Set(store.SecretKey("web-token"), "", []byte("wrong"))
	if _, errs, code := e.run("", "web", "echo", "--message", "x"); code == 0 {
		t.Errorf("wrong token must fail, stderr %q", errs)
	}
}

func TestPrescan(t *testing.T) {
	for _, c := range []struct {
		args              []string
		cfg, target, tool string
		completing        bool
	}{
		{[]string{"gh", "issues", "--x", "1"}, "", "gh", "issues", false},
		{[]string{"--config", "c.yaml", "gh", "issues"}, "c.yaml", "gh", "issues", false},
		{[]string{"--config=c.yaml", "-o", "gh"}, "c.yaml", "gh", "", false},
		{[]string{"__complete", "gh", ""}, "", "gh", "", true},
	} {
		cfg, target, tool, completing := prescan(c.args)
		if cfg != c.cfg || target != c.target || tool != c.tool || completing != c.completing {
			t.Errorf("prescan(%v) = %q %q %q %v", c.args, cfg, target, tool, completing)
		}
	}
}

// Servers that reject requests with a JSON-RPC error whose id is null (Slack
// does this) must still have their message shown, not a bare "Bad Request".
func TestHTTPErrorBodyIsShown(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"jsonrpc":"2.0","id":null,"error":{"code":-32600,"message":"App is not enabled for MCP access"}}`))
	}))
	t.Cleanup(srv.Close)
	e := newEnv(t, fmt.Sprintf("connectors:\n  bad:\n    url: %s/mcp\n", srv.URL))
	_, errs, code := e.run("", "sync", "bad")
	if code == 0 || !strings.Contains(errs, "server said: HTTP 400: App is not enabled for MCP access") {
		t.Errorf("exit %d, stderr %q", code, errs)
	}
}
