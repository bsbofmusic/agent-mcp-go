# Security model

AMG grants authenticated clients the ability to read and modify workspace files and execute commands as the server's OS user. **Possession of its Bearer token is trusted OS-user code-execution authority.** Deploy it only for clients and operators you trust with that account.

## OS account and workspace boundary

Use a dedicated unprivileged account with only the files and permissions it needs. Keep the token, configuration, and private state outside `work_root`, and avoid granting the account unrestricted sudo or access to unrelated secrets.

Built-in workspace file operations use root-relative filesystem access (`os.Root`) to prevent traversal and symlink escapes. Linux also passes ripgrep a directory descriptor. macOS and Windows recheck the search directory's identity before launch, so use a trusted local workspace where other users cannot rename its directories. Shell, Git, and external programs execute with the account's ordinary OS permissions and inherited environment, including access outside `work_root` where those permissions allow it.

Ignore patterns are discovery filters, not access controls. Project instructions, Skill documents, files, and upstream tool results are untrusted input to an agent; inspect them with the same care as other source material.

## Authentication and network exposure

AMG refuses a non-loopback listener. Expose it remotely only through your own HTTPS reverse proxy or tunnel, using the correct `public_url` and preserving required headers. HTTP Host and browser Origin checks supplement Bearer authentication; they do not replace it.

A request with a missing or invalid Bearer token is rejected as unauthorized before the Host or Origin value is examined. By default only the configured `public_url` origin is accepted; list additional browser or desktop client origins in `allowed_origins`. Each entry is a bare origin with scheme and host, without path, query, fragment, or trailing slash, or `*`. The entry `*` disables the browser-side origin restriction and should be used only when another control keeps the deployment safe. See the [configuration reference](configuration.md#client-origins).

Create a random token with at least 32 characters after trimming whitespace and store it at an absolute path in a private directory. Linux and macOS reject group or other permissions. Windows requires the server account to own the token file and restricts DACL grants to that account, Local System, and built-in Administrators. Protect configuration and state with private permissions as well. The server reads the token at startup. To rotate it, replace the private token, restart AMG, and update authorized clients and ingress credentials as applicable. [Windows configuration](configuration.md#first-run-on-windows)

Do not put tokens in repository files, URLs, screenshots, shell history, or shared logs. Do not expose your server process environment to untrusted users. MCP authentication accepts the static owner Bearer header and, when `oauth.enabled` is set, access tokens from the built-in OAuth 2.1 server. Neither grants per-tool authorization: any authorized client can call every tool within that OS account.

### OAuth tokens

An OAuth client receives the same account authority as the owner token; the consent page is the only gate. Completing consent requires typing the owner Bearer token, so an attacker who can reach `/oauth/authorize` still cannot mint a grant without it. Keep `oauth.enabled` off when no hosted client needs it — the discovery endpoints are unauthenticated by design.

`<state_dir>/oauth/state.json` has mode `0600` on Linux/macOS and inherits the state directory ACL on Windows. It holds SHA-256 digests of access tokens, refresh tokens, and client secrets. A stolen state file exposes a verifier for low-entropy client secrets. Choose client secrets with real entropy and keep the state directory private.

Redirect URIs are validated before anything is issued. The authorization endpoint never redirects to an unvalidated `redirect_uri`; it returns a 400 instead, so a hostile `redirect_uri` cannot turn the consent page into an open redirect. Authorization codes live five minutes and are single-use and PKCE-bound; consent tickets live ten minutes and are single-use and CSRF-bound. Dynamic registration, authorization ticket minting, and passkey verification are rate limited (`<token>` and `Bearer <token>` forms are both checked in constant time). The consent page sets `Referrer-Policy: same-origin` and `Content-Security-Policy: default-src 'none'; style-src 'unsafe-inline'; base-uri 'none'; frame-ancestors 'none'` (omitting `form-action` so Chromium/WebKit do not block the post-consent `303 See Other` redirect chain to external OAuth callbacks), and `POST /oauth/authorize` rejects cross-origin, empty, or duplicate `Origin` headers (accepting opaque `Origin: null` only when a single browser Fetch Metadata header `Sec-Fetch-Site: same-origin` is present).

Refresh tokens deliberately do not rotate, matching hosted-client expectations. Both TTLs default to `0`, meaning the server never expires an access or refresh token on its own; a stolen token therefore stays valid until an operator revokes it. That is the deliberate trade: an unattended hosted client never loses its connection to an aged-out credential, and revocation — not expiry — is the security control. Revoke through `/oauth/revoke` (an access token or the refresh token that issued it), replace `oauth/state.json` while AMG is stopped, or set a positive `access_token_ttl_seconds` / `refresh_token_ttl_days` when a bounded lifetime is required. Because the never-expiring default removes the only automatic cleanup, treat `oauth/state.json` as a credential store: it is `0600`, it holds digests only, and the consent password (the owner Bearer token) is never written there. Access tokens, refresh tokens, and dynamic clients are capped (512/256/128) and expired entries — when a positive TTL is configured — are swept on each request.

`/healthz` is unauthenticated and returns `ok\n` with an `X-AMG-Version` header naming the build. It does not inspect authorization or establish end-to-end MCP health. The version header lets anyone who can reach the endpoint learn which release runs; keep `/healthz` off public ingress if that matters for your deployment.

## Transfer URLs are credentials

Authenticated tools can issue upload/download URLs with **160-bit random identifiers** and a **20-minute lifetime**. Requests to these capability URLs do not require the MCP Bearer header. Anyone with a live URL can exercise the authority granted by that URL until expiry; protect the entire URL as a secret.

Avoid logging `/transfer/` paths in public analytics or access logs, and use HTTPS remotely. Tokens/tickets are process-local and do not survive restart. Uploads default to no-clobber; explicit `overwrite=true` permits replacement. Limits apply at AMG and may also apply at the proxy or client.

## File import fetches public HTTPS only

`file_transfer action=import` with a file object makes one outbound HTTPS GET to its `download_url`. It does not verify who issued the URL and keeps no domain allowlist; the defense is against reaching internal services. The URL must use `https` on port 443 without user info or a fragment, and the host must not be `localhost` or an address that is private, loopback, link-local (including cloud metadata such as `169.254.169.254`), CGNAT, documentation, benchmarking or otherwise reserved. The address check runs again on the IP actually dialed and on each of at most five redirects, the `Referer` header is dropped on redirect, no proxy, cookie or caller credential is used, and the body is bounded by `max_file_bytes`. The destination must be a new path inside `work_root`.

## Concurrency limits

`edit_file(mode=write)`, `edit_file(mode=replace)` and `edit_file(mode=batch)` stage writes and rename them within a pinned `os.Root` parent directory. `mode=replace` and `mode=batch` also recheck source identity, mode, size, and mtime immediately before rename. This check does not serialize external editors, Git commands, or other AMG instances. Atomic replacement depends on the OS and filesystem. Avoid concurrent writers to the same file or checkout and use separate `git worktree` directories for parallel agents.

On Windows, `edit_file` and transfer overwrites check the current regular file's owner, group, and DACL against the staged file before writing and again before replacement. AMG refuses a mismatch so a staged file cannot inadvertently broaden access. New files inherit the parent directory's permissions.

## Request diagnostics

Authenticated MCP traffic emits server-generated request identifiers, parent correlation, allowlisted MCP method/tool names, phases, outcomes and elapsed milliseconds to the process logger. Cancellation is recorded even while a handler is still unwinding. The HTTP outcome `returned` means the transport handler returned; the corresponding RPC outcome describes tool success or failure.

An active recognized RPC that exceeds two seconds emits at most one `slow` event with `level: WARN` and its current server-owned stage. File stages distinguish open from read; shell stages distinguish start from output wait. Shared MCP stages distinguish route discovery and upstream connect/list/call/close. Concurrent fallback workers retain a single parent scan stage without logging dynamic target identities. HTTP streams and unknown notification methods do not get this warning. The warning never cancels or replays an operation, and completion still records the outcome and elapsed time.

`amg_request` events omit commands, arguments, paths, client identifiers, headers, request bodies, results and raw exception text. Unknown method/tool labels become `other`. Transfer capability URLs are never included.

Successful HTTPS file imports emit a separate `amg_file_import` event with the final request's hostname after redirects (`host`), the supplied workspace destination (`path`) and the byte count (`bytes`). The signed download URL and query are omitted. Restrict access to the process log or journal because destination paths may be sensitive. Your existing log retention policy applies.

## Reporting a vulnerability

Do not post tokens, private URLs, confidential files, or a working exploit against a live deployment in a public issue. Check the [repository's security advisories](https://github.com/bsbofmusic/agent-mcp-go/security/advisories) for an available private reporting option. If private reporting is unavailable, open a minimal issue requesting a private contact without disclosing exploit details. This project does not promise a response SLA or a managed security service.
