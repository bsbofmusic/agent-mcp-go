# Security Policy

## Supported Versions

Security fixes are released on the latest minor release line (`v4.2.x`).

## Security Model

AMG gives an authenticated MCP client execution authority as the OS user running the server. Always run HTTP deployments under a dedicated unprivileged account, bind to loopback behind a TLS reverse proxy, and review [docs/security.md](docs/security.md) before exposing an endpoint.

## Reporting a Vulnerability

Please report security issues privately via [GitHub Security Advisories](https://github.com/bsbofmusic/agent-mcp-go/security/advisories/new) instead of opening a public issue. Include reproduction steps, affected version, and OS/architecture.
