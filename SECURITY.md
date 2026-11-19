# Security policy

mcp2cli handles OAuth tokens and API secrets, so security reports are welcome.

## Reporting a vulnerability

Report privately through GitHub: **Security → Report a vulnerability** on this repository. Do not open a public issue.

Include the version (`mcp2cli --version`), your OS, and steps to reproduce. You should get a reply within a week.

## Scope

In scope:

- Secrets or tokens written to disk unencrypted, to logs, to the terminal, or to the wrong server.
- OAuth flow flaws: redirect handling, state/PKCE, `resource` binding, refresh-token handling.
- Command or argument injection through config, tool schemas or server responses.

Out of scope:

- MCP servers themselves, and what their tools do once you call them.
- `cmd:` secret references running the command you configured. That is the feature.
