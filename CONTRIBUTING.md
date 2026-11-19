# Contributing

```sh
make test    # go test -race
make lint    # golangci-lint
make vuln    # govulncheck
make secrets # gitleaks over the git history
make check   # all of the above
```

CI runs the same checks plus CodeQL on every pull request.

- Keep changes small and covered by tests. `internal/testserver` is a real MCP server for end-to-end tests; `internal/auth/auth_test.go` has a fake OAuth server.
- Never log, print or persist a resolved secret or token. Tests use the in-memory store, never the OS keychain.
- Don't commit real configs, tokens, client IDs or company-specific connector setups.
