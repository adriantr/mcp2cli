# mcp2cli

[![CI](https://github.com/adriantr/mcp2cli/actions/workflows/ci.yml/badge.svg)](https://github.com/adriantr/mcp2cli/actions/workflows/ci.yml)
[![CodeQL](https://github.com/adriantr/mcp2cli/actions/workflows/codeql.yml/badge.svg)](https://github.com/adriantr/mcp2cli/actions/workflows/codeql.yml)
[![License: MIT](https://img.shields.io/badge/license-MIT-blue.svg)](LICENSE)

Use MCP servers as command-line tools.

```sh
mcp2cli <connector> <tool> [--param value ...]

mcp2cli github create_issue --owner me --repo app --title "Bug" --labels bug --labels p1
mcp2cli linear list-issues --assignee me -o json
```

Each connector in the config becomes a command. Each of its tools becomes a subcommand, with one flag per input-schema property. Tool lists are cached, so `--help` and tab completion don't start the server.

## Install

Download a binary from [Releases](https://github.com/adriantr/mcp2cli/releases), or build it:

```sh
go install github.com/adriantr/mcp2cli/cmd/mcp2cli@latest   # Go 1.26+
# or, from a clone (macOS: also signs the binary, see below)
make install                                                # → ~/.local/bin/mcp2cli
```

### macOS: one Keychain prompt instead of one per build

macOS remembers which program may read a Keychain item. An unsigned binary is identified by its hash, which changes with every build, so each upgrade asks again: *"mcp2cli wants to use your confidential information stored in 'mcp2cli OAuth: …'"*.

Sign it with a fixed certificate and the approval sticks:

```sh
make signing-cert   # once per machine: self-signed code-signing cert in your login keychain
make install        # builds and signs with it
```

Run any command that reads a secret and click **Always Allow** once per Keychain item. Later `make install` builds are signed with the same certificate and keep access. Set `CODESIGN_IDENTITY` to use an existing signing identity (e.g. an Apple Developer ID) instead.

## Configure

Config is read from `$MCP2CLI_CONFIG`, else `~/.config/mcp2cli/config.yaml`. See [config.example.yaml](config.example.yaml). Claude Desktop / Cursor `mcpServers` JSON works as-is.

```yaml
connectors:
  github:                       # stdio
    command: npx
    args: ["-y", "@modelcontextprotocol/server-github"]
    env:
      GITHUB_PERSONAL_ACCESS_TOKEN: keyring:github-pat
  linear:                       # streamable HTTP + OAuth
    url: https://mcp.linear.app/mcp
    auth: oauth
```

Options per connector: `command`, `args`, `env`, `cwd` | `url`, `headers`, `auth: oauth`, `oauth: {client_id, client_secret, client_metadata_url, scopes, redirect_port}`, `timeout`, `disabled`.

### Secret references

Values in `env`, `headers`, `args` and `oauth.client_secret` are resolved when a call runs. They are never written to disk or logged.

| Reference | Source |
|---|---|
| `keyring:NAME` | OS keychain, stored with `mcp2cli secret set NAME` |
| `op://vault/item/field` | 1Password CLI (`op read`) |
| `cmd:COMMAND` | stdout of `sh -c COMMAND` |
| `env:NAME`, `${NAME}`, `${NAME:-default}` | environment |

References can be embedded in a string: `"Bearer ${keyring:token}"`. Put secrets in `env`, not `args`, because process arguments are visible in `ps`.

## Calling tools

- **Flags come from the schema.** `repoName` becomes `--repo-name`. Help shows real types (`string`, `int`, `number`, `json`).
  - Booleans are switches.
  - Arrays take a repeatable flag or a JSON array: `--ids '[1,2]'`.
  - Objects take JSON.
- **Only flags you set are sent**, so the server's defaults apply to everything else.
- **`--json '{...}'`, `--json -` (stdin) or `--json @file`** set the base arguments. Flags override their fields.
- **`-o text|json|raw`** controls output:
  - `text` (default) prints the text content.
  - `json` prints `structuredContent`, or the text content parsed as JSON.
  - `raw` prints the full result.
- **`--schema`** prints the tool's input schema.
- **Exit codes:** 0 on success. 1 on a tool error (`isError`, printed to stderr), a usage error, or a connection error.
- **Name clashes:** properties named like built-in flags (`json`, `output`, `timeout`, `schema`) become `--arg-<name>`.

## Commands

```
mcp2cli list [--json]               connectors, tool counts, cache age, auth state
mcp2cli sync [connector...]         refresh cached tool lists (in parallel)
mcp2cli auth login <connector>      OAuth in the browser (--no-browser prints the URL)
mcp2cli auth status [connector...]  expiry, refresh token, scopes (never the token)
mcp2cli auth logout <connector>
mcp2cli secret set|rm|ls            keychain secrets for keyring:NAME
mcp2cli config path|validate
mcp2cli completion bash|zsh|fish|powershell
```

## OAuth

`auth login` follows the MCP authorization spec:

1. Protected Resource Metadata discovery from the 401 challenge.
2. Authorization server metadata.
3. Client registration: a pre-registered client, a Client ID Metadata Document, or Dynamic Client Registration.
4. Authorization code with PKCE S256 and the RFC 8707 `resource` parameter, through a one-shot loopback callback on `127.0.0.1`.

Normal calls never open a browser:

- They use the stored token and refresh it shortly before it expires.
- On a 401 they force one refresh and retry.
- If that fails, they tell you to run `auth login`.
- Refreshes send `resource` too.
- Refreshes run under a cross-process file lock and re-read the store afterwards. Parallel invocations refresh once, which keeps servers that rotate refresh tokens from logging out all but one caller.

Credentials are keyed by connector name plus a hash of the server URL. Changing the URL invalidates them, so a token is never sent to a server it wasn't issued for.

## Storage

| What | Where |
|---|---|
| Secrets, OAuth tokens | OS keychain via [99designs/keyring](https://github.com/99designs/keyring): macOS Keychain, Windows Credential Manager, Secret Service, KWallet, pass |
| Encrypted file fallback | `~/.config/mcp2cli/keyring/` (`MCP2CLI_KEYRING_BACKEND=file`, password from `MCP2CLI_KEYRING_PASSWORD` or a prompt) |
| Tool cache (24h TTL, invalidated when the connector definition changes) | `~/.cache/mcp2cli/tools/` |
| stdio server stderr | `~/.cache/mcp2cli/logs/<connector>.log` |

## Development

```sh
make test     # go test -race
make check    # tests, golangci-lint, govulncheck, gitleaks
```

See [CONTRIBUTING.md](CONTRIBUTING.md) and [SECURITY.md](SECURITY.md).

`internal/testserver` is an MCP server the end-to-end tests use. It speaks stdio, or HTTP with an optional bearer token. The OAuth tests run a fake authorization server with refresh-token rotation.

## Not yet

- A daemon that keeps sessions warm (npx servers cold-start on every call).
- The device authorization grant for SSH/headless login.
- Token revocation on logout.

## License

[MIT](LICENSE)
