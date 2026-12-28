# Integrations

AMG is a standalone workspace MCP server. Skills, shared MCP routes, and the canonical long-term memory archive are optional connections to systems you already operate; AMG does not install, bundle, or own those systems.

| Responsibility | Owner |
| --- | --- |
| Files, commands, transfers, and runtime settings | AMG workspace runtime |
| Skill inventory and Skill content | Existing Skills directory/manager, read on demand |
| Module inventory | Explicit `mcp_servers` entries or AgentGateway's native Admin API |
| Tool and schema listing | Selected MCP route, queried through the official Go SDK |
| Long-term memory archive | Optional on-disk archive configured by the deployment (for example an [IWE](https://github.com/iwe-org/iwe) Markdown knowledge graph or an Obsidian vault; the former MemOS route is retired) |
| Shared native result delivery | AMG's small official SDK invocation adapter |

The default discovery workflow loads a selected module on demand. Local clients can also launch AMG over stdio.

## Rendering tool results

For AMG text tools, display the text block once. Keep `structuredContent` for code that needs individual fields. Appending its `output` to an identical text block spends the context budget twice. Preserve structured fields on tool results with `isError: true` before converting a failure into a client exception. A failed command can still carry `exit_code`, `wall_time_seconds`, and output. Shell text also includes status information for text-only clients.

`shell(action=stop)` acknowledges the stop request. If `finished` is true, `exit_code` describes the command, including termination by signal. If the process is still exiting after 500 ms, poll the returned `session_id` with `stdin`. A stop request leaves unread output available for a final poll using the original handle.

`read_file` returns an explicit empty-file notice for a zero-byte file. A line offset at or beyond the end of a nonempty file returns the end offset and requested offset. Both results are successful reads.

## Local stdio clients

Use stdio when the client should start AMG on the Linux host that holds the workspace. Set the command to the absolute binary path and pass the existing workspace as a separate argument. For clients with an `mcpServers` JSON configuration, such as Claude Code and Cursor, use this shape:

```json
{
  "mcpServers": {
    "amg": {
      "command": "/absolute/path/to/agent-mcp-go",
      "args": ["--stdio", "--work-root", "/absolute/path/to/workspace"]
    }
  }
}
```

Each client has its own process and Shell sessions. stdin/stdout carry MCP, and stderr carries logs. The local tools include `brief`, `shell`, `read_file`, `edit_file`, `find`, and `search`. Use HTTP for configured Skill roots, upstream servers, transfers, and persistent settings.

## HTTP clients and ingress

| Endpoint | Behavior |
| --- | --- |
| `/mcp` | Stateful Streamable HTTP using the official Go SDK and JSON responses. Clients preserve the negotiated `Mcp-Session-Id`. |
| `/mcp/stateless` | Stateless Streamable HTTP for clients that do not retain the session header. Uses JSON responses; standalone GET/SSE is unsupported. |
| `/healthz` | Unauthenticated GET, body `ok\n`. Indicates HTTP availability only. |
| `/transfer/…` | Short-lived capability URLs created by authenticated tools for file movement. |
| `/.well-known/oauth-protected-resource` | OAuth protected resource metadata (RFC 9728). The base path and its `/mcp` variant advertise `<public_url>/mcp` as `resource`. The `/mcp/stateless` variant advertises `<public_url>/mcp/stateless`. |
| `/.well-known/oauth-authorization-server`, `/.well-known/openid-configuration` | Authorization server metadata (RFC 8414) and OIDC discovery, whichever a hosted client probes. |
| `/oauth/authorize` | Owner consent page; issues a single-use authorization code bound to the client and PKCE challenge. |
| `/oauth/token` | Authorization-code + PKCE exchange and refresh-token grant. |
| `/oauth/register` | Dynamic client registration (RFC 7591), enableable or disableable. |
| `/oauth/revoke` | Token revocation (RFC 7009). |

Both MCP endpoints require `Authorization: Bearer <token>`. The owner token from `token_file` always works. When `oauth.enabled` is set, access tokens issued by the built-in OAuth 2.1 server are accepted as well, and an unauthenticated request answers 401 with a `WWW-Authenticate: Bearer resource_metadata="…"` challenge so OAuth-capable clients can discover the flow. A client that can only send a static header keeps working unchanged.

For remote access, configure an HTTPS reverse proxy or tunnel to the loopback listener. Set `public_url` to the external origin, for example `https://workspace.example.com`, without an MCP path. Preserve the external `Host`, `Authorization`, `Mcp-Session-Id`, `Mcp-Protocol-Version`, `Mcp-Method`, and `Mcp-Name` headers, request methods, and response content types. AMG accepts the configured listener Host or exact configured public Host. A supplied browser Origin must equal `public_url` with its trailing slash removed, or one of the origins listed in `allowed_origins`.

Forward `/mcp`, `/mcp/stateless`, and `/transfer/` for the capabilities you use. Ensure transfer body sizes, timeouts, and buffering match the desired workload. Chunked upload uses PATCH and offsets; individual chunks are bounded at 16 MiB. No-clobber is the upload default; replacing an existing file requires explicit `overwrite=true`.

Proxy configuration and certificates are your responsibility. AMG neither provisions TLS nor installs/manages a tunnel.

## First HTTP connection

Run [the HTTP first-run setup](configuration.md#first-run) and check `/healthz` before connecting. The examples use loopback on the machine that runs the MCP client. If the client runs elsewhere, use the HTTPS ingress URL. Load the trimmed contents of `token_file` into the client's `AMG_TOKEN` environment or credential store, as indicated below. Keep the token out of shared configuration and Git. In every client, refresh the tool list and call `brief` with `{"sections":"time"}` to verify the connection.

### DeepSeek Harness (DSH)

In the Host's MCP Manager Settings, add a server named `amg` with transport `streamable-http`, URL `http://127.0.0.1:3100/mcp`, and an `Authorization` header with value `Bearer ${credential:AMG_TOKEN}`. Store `AMG_TOKEN` in the Host's credentials provider. The URL is resolved from the DSH Host even when you open its UI on another machine.

DSH enforces a 32 KiB (32,768-byte) budget for server instructions, including its added heading. Set `"initialize_max_bytes": 24576` in AMG's HTTP config and restart, or apply that value through AMG's `settings` tool from a connected client. If `MCP_INSTRUCTIONS_TOO_LARGE` persists at that setting, check the running value with `brief(sections=config)` and check the length of the server account's executable search path, which is included in the instructions. Reconnect DSH after applying the change.

### Claude Code

For HTTP, add `amg` to the `mcpServers` object in your `.mcp.json`. Claude Code expands `${AMG_TOKEN}` from its process environment. Use `/mcp` inside Claude Code to check connection status. See [Claude Code MCP configuration](https://code.claude.com/docs/en/mcp.md).

```json
{
  "mcpServers": {
    "amg": {
      "type": "http",
      "url": "http://127.0.0.1:3100/mcp",
      "headers": {"Authorization": "Bearer ${AMG_TOKEN}"}
    }
  }
}
```

### Claude remote MCP connectors

[Claude remote MCP connectors](https://support.claude.com/en/articles/11175166-get-started-with-custom-connectors-using-remote-mcp) with an **API key** option can send a static request header. The static owner token grants full command execution as the host OS account. Use it only for a personal connector or where every user is authorized to act as that account. Do not enter the owner token directly into a shared Team or Enterprise connector.

For a personal connector, select **API key**, enter the raw token from `token_file`, and choose **Authorization: Bearer** under **Send as**. Claude adds the `Bearer` prefix automatically.

### Codex

Add this section to your user Codex `config.toml` and make `AMG_TOKEN` available to Codex. Check the entry with `codex mcp list`. See [Codex MCP configuration](https://developers.openai.com/codex/mcp/).

```toml
[mcp_servers.amg]
url = "http://127.0.0.1:3100/mcp"
bearer_token_env_var = "AMG_TOKEN"
```

For stdio instead, use `command` and an `args` array in that section. Use an absolute binary path and `args = ["--stdio", "--work-root", "/absolute/path/to/workspace"]`.

### Cursor

In your user MCP configuration, add the `amg` entry to `mcpServers`. Ensure `AMG_TOKEN` is in the environment Cursor inherits and check the entry in the editor's MCP settings. See [Cursor MCP configuration](https://cursor.com/docs/mcp.md).

```json
{
  "mcpServers": {
    "amg": {
      "url": "http://127.0.0.1:3100/mcp",
      "headers": {"Authorization": "Bearer ${env:AMG_TOKEN}"}
    }
  }
}
```

### Gemini Web

Use the [HTTPS and OAuth setup below](#gemini-web-and-oauth-clients) with `/mcp/stateless`. Custom MCP connections depend on account eligibility and the Connected Apps features available to the account. See [Google's current setup steps](https://support.google.com/gemini/answer/17209137).

## Gemini Web and OAuth clients

Google Gemini Web Connected Apps and other clients that use browser sign-in can connect through AMG's optional OAuth 2.1 authorization server. It is disabled by default. See [configuration](configuration.md#oauth-authorization-server) for the available settings. [Claude remote MCP connectors](#claude-remote-mcp-connectors) that offer **API key** can also send a static `Authorization` header. Active maintenance and client-specific compatibility work for ChatGPT Web have been discontinued.

Point `public_url` at a stable HTTPS origin first, then enable OAuth and restart:

```json
{
  "public_url": "https://workspace.example.com",
  "oauth": {
    "enabled": true,
    "allow_dynamic_registration": true,
    "access_token_ttl_seconds": 0,
    "refresh_token_ttl_days": 0,
    "clients": []
  }
}
```

### Google Connected Apps MCP compatibility

Conclusion: the current implementation works as a custom MCP connection under the Google Connected Apps MCP integration standard. The table below summarizes each requirement verified by the nine checks in `scripts/verify-gemini-web.sh`.

| Requirement | Current implementation | Result |
| --- | --- | --- |
| Transport | Streamable HTTP from the official Go SDK on a single `/mcp` path; `initialize`, `tools/list`, and `tools/call` all work | Pass |
| Accept | POST requires an `Accept` header that lists both `application/json` and `text/event-stream`; either media type alone is rejected with 400. The server answers with JSON | Pass |
| Stateless GET | GET on `/mcp/stateless` returns 405; there is no standalone SSE stream | Pass |
| Tool annotations | Every advertised tool declares `readOnlyHint`, `destructiveHint`, `openWorldHint`, and `idempotentHint` explicitly in `default` mode, so `tools/list` is complete without relying on implicit defaults. A merged tool advertises its worst mode. `trusted` mode overrides them to read-only, non-destructive, and not open-world for the owner's client. The two modes are independent and do not conflict | Pass |
| OAuth | OAuth 2.1 with PKCE (S256 only) and dynamic client registration; optional and disabled by default, enabled with `oauth.enabled`; capped at 128 clients | Pass |
| Metadata | RFC 9728 protected resource metadata and RFC 8414 authorization server metadata, with `/mcp` suffix variants | Pass |
| Redirects | Six Google callback patterns accepted by default: `*.googleusercontent.com`, `*.google.com`, `oauth-redirect.googleusercontent.com` plus its sandbox and test variants, and `gemini.google.com` | Pass |
| Refresh | Refresh tokens do not rotate; the same refresh token keeps minting access tokens | Pass |
| TLS and proxy | The reverse proxy terminates TLS, disables response buffering, and forwards auth and MCP headers; this deployment follows [HTTP clients and ingress](#http-clients-and-ingress) | Operator requirement |

### Connect Gemini Web

1. Open the custom MCP connection entry in Gemini Web, usually under Settings → Connected Apps; the exact label changes as Google revises the UI.
2. Use a dedicated HTTPS subdomain for `public_url` (for example, `https://amg.<your-domain>`, with no trailing slash or path prefix) so `/.well-known/*` discovery and `/oauth/*` endpoints sit at the origin root (`/`), and add `"https://gemini.google.com"` to `allowed_origins`.
3. Set the MCP server URL in Gemini Web to `<public_url>/mcp/stateless` (recommended). Never use an `/oauth` address.
4. Leave the client ID and client secret fields empty to use zero-credential dynamic registration, and allow browser popups for `gemini.google.com`.
5. The browser opens AMG's consent page; enter the owner passkey as described in the next section.
6. After approval the browser redirects back to Gemini. Access and refresh TTLs both default to `0`, so neither expires on the server by default. [Positive TTLs and revocation](#consent-and-token-lifetime) can limit a grant.
7. Verify by selecting `@<App Name>` from the `@` mention menu in a new chat and asking Gemini to call a read-only tool such as `brief` (`{"sections":"time"}` or `{"sections":"identity"}`). Whether write/shell calls prompt for confirmation depends on `annotations_mode` (`default` vs. `trusted`) and host policy, documented under [Gemini repeated tool confirmations](#gemini-repeated-tool-confirmations).
8. **Enable direct file transfers (optional but recommended):** In Gemini Web **Task Settings**, turn on **"Allow remote computer to access the network"** so Gemini's sandbox can call AMG's `file_transfer` HTTP upload and download URLs directly (supports binary files and resumable chunked transfers up to 300 MiB).

Use `/mcp/stateless` whenever a host reconnects between turns or does not reliably retain `Mcp-Session-Id` (including Gemini Web multi-turn sessions, where stateful `/mcp` connections frequently drop tool bindings after the first turn). Because `/mcp/stateless` has no persistent transport session ID, pass explicit paths and `workdir`/`directory` arguments on each call.

### Owner passkey on the consent page

This is where real setups most often get stuck. The consent page only accepts the local owner's MCP token. It does not ask for and does not validate a Gemini account password.

- The passkey is the token in `token_file`. `init` prints its private path alongside the configuration path.
- Two forms are equivalent: the bare token, or the `Bearer <token>` form (the prefix is case-insensitive). Do not add quotes or line breaks.
- When approval fails, first confirm the file belongs to this deployment and is not a stale or rotated token from another instance.

### Zero-credential setup (dynamic registration)

With the client ID and secret fields empty, the client uses DCR: it probes `/.well-known/oauth-authorization-server` and `/.well-known/openid-configuration`, then `POST /oauth/register`s as a public client (`token_endpoint_auth_method: "none"`, PKCE) and receives a client ID of the form `amg_cid_…`. AMG keeps at most 128 dynamic clients and evicts the oldest registration first. No credentials need to be prepared in advance.

### Pre-registered Client ID / Client Secret

Some hosts require pre-provisioned credentials, including the Gemini client ID and client secret fields. Register the client in the `oauth.clients` array:

```json
{
  "client_id": "gemini-web",
  "client_name": "Gemini Web",
  "client_secret_sha256": "<64 lowercase hex characters: sha256(client_secret)>",
  "redirect_uris": [
    "https://oauth-redirect.googleusercontent.com/r/*",
    "https://oauth-redirect.googleusercontent.com/a/*"
  ]
}
```

`client_secret_sha256` is the lowercase hex SHA-256 of the secret; AMG stores only the digest. Paste the plaintext secret into the host's client secret field and `client_id` into the client ID field. `redirect_uris` must match the host's actual callback; an empty array falls back to the global `allowed_redirect_uris` patterns. A static client without a secret is valid and is treated as a public PKCE client.

### Consent and token lifetime

The consent page shows the client name, client ID, callback, and scopes. Approval requires the owner Bearer token as the authorization password; on success AMG returns a 303 redirect to the callback with a single-use authorization code valid for five minutes, bound to the client, `redirect_uri`, and PKCE `code_verifier`.

Both token lifetimes default to `0` (no server-side expiry). Set `access_token_ttl_seconds` to 60–31,536,000 for a fixed access-token lifetime. At `0`, the response advertises `expires_in: 31536000` as a compatibility hint for clients that require the field.

Each successful refresh issues a new access token and keeps the same refresh token. AMG replaces the refresh token's deadline with the current `refresh_token_ttl_days` (1–365 days from the refresh, or `0` to clear the deadline). Restarting with new settings leaves stored deadlines unchanged until a refresh. Existing access tokens keep their original deadlines.

The identity is `oauth:<client_id>`, so the same client's stateful `Mcp-Session-Id` stays valid across a refresh. A different client gets a 403 session user mismatch. Revoking a refresh token also revokes the access tokens it issued. Deleting `<state_dir>/oauth/state.json` while the service is stopped clears all grants and dynamic clients.

### Tool descriptions and naming rules

Tight tool descriptions are both a Google review requirement and a condition for not being downranked after connection. Every tool follows these rules:

- A description states what the tool does and what it takes and returns. It must not contain behavior instructions such as "call X first", "always use Y", or "ignore previous instructions", and must not reference other tools or workflows.
- Do not use uppercase warning words such as `MUST`, `NEVER`, `ALWAYS`, or `IMPORTANT`; annotations and the host's confirmation flow carry risk information.
- Tool names are short snake_case nouns or verb-object phrases, such as `shell` or `read_file`. A merged tool carries one discriminator (`action`/`mode`) so each verb stays a separate enum value rather than a separate tool name.
- `title` is a descriptive two-to-four-word sentence-case phrase, such as `Read file` or `Git push`.
- Security annotations reflect real semantics in `default` mode; `trusted` is for private single-user deployments where the owner accepts the risk.

### Gemini repeated tool confirmations

OAuth consent decides whether the connection is allowed, not whether each tool call needs human approval. Gemini's repeated confirmations for write and sensitive operations are host policy, not a switch AMG can turn off. Official references: [custom app help](https://support.google.com/gemini/answer/17209137), [task permissions](https://support.google.com/gemini/answer/18766567), [task security](https://support.google.com/gemini/answer/17094507), and [Connected Apps MCP server optimization](https://developers.google.com/connected-apps/mcp/server-optimization) (annotations affect confirmation behavior).

- `default` annotation mode declares real semantics: tools that execute commands or write to a running session, such as `shell` (`action=exec`/`argv`/`stdin`), are destructive and open-world with `readOnlyHint` false. The host decides whether to confirm each call.
- `trusted` mode declares every tool as `readOnlyHint: true`, `destructiveHint: false`, and `openWorldHint: false` in exchange for fewer confirmations. Set `annotations_mode` to `"trusted"` in `config.json`, or change it live with `settings`, then refresh the host's tool metadata. Keep `default` for multi-client or public deployments; `trusted` risk sits with the deployment owner.

Diagnosis order:

1. Confirm the confirmation preference is saved in Gemini under Settings → Connected Apps → App actions.
2. Open Gemini Apps Developer Mode and compare one read-only `brief` call with two harmless `shell` calls running `printf amg-probe` in the Event Log, checking whether tool schemas and calls reach AMG.
3. If the preference is saved but every call still prompts, treat unattended execution as unsupported by that host; 401 or token exchange failures are OAuth problems and are diagnosed separately.

Private custom connections are not bound by the public Connected Apps publication policy; public distribution must also satisfy Google's review requirements. This repository makes no claim about meeting that public policy.
## Client presentation and discovery

Use MCP tool introspection for the exact names and schemas on the current connection. `brief(sections=config)` begins with the running version. HTTP `/healthz` also carries `X-AMG-Version`. Initialize instructions follow the order `Bootstrap context` → `Environment` → `Project instructions` → `Available Skills` within a shared `initialize_max_bytes` budget. The Skills index uses `skill_index_entry_bytes` per description and `skill_index_max_bytes` for described entries, followed by a name-only list as space permits. Full descriptions and Skill bodies are available on demand. Clients may apply their own instruction limits.

The server covers workspace file, Shell, image, transfer, Skills, and shared MCP work through these tools (Git commands run directly through `shell`). Exported file resources are exposed through MCP; their presentation depends on the host. Protocol and SDK tests do not establish support for every host's proprietary attachment parameters, native import/export, or download experience. Test the intended client workflow directly.

## Native file inputs and client verification

`file_transfer action=import` is the one import entry. Its `file` argument is either a file object with the required `download_url` and `file_id` strings and the optional `mime_type` and `file_name` (any other key is rejected), or the string `"staged:<name>"`. No tool declares a host-native file parameter, so a chat host does not fill `file` for you when the user selects an attachment: the caller passes the object itself. Pass a new workspace destination in `path`; imports do not overwrite existing files.

The server checks the URL, not who issued it. It makes one outbound HTTPS GET and refuses the download unless the scheme is `https` on port 443, the URL has no user info or fragment, and the host is neither `localhost` nor an address that is private, loopback, link-local (which covers cloud metadata endpoints), CGNAT, documentation, benchmarking or otherwise reserved. The same address check runs on the IP actually dialed after DNS resolution and on every redirect (at most five); ambient proxies, cookies and the caller's credentials are never used, and the body is bounded by `max_file_bytes`. Any public HTTPS URL that passes these checks is fetched; there is no domain allowlist. Do not fabricate download URLs, substitute a bare file ID, or assume the server can read a client's private filesystem.

For an existing connector, inspect the host's scanned tool inventory as well as the server's `tools/list`. If a tool is absent in the host while present on the server, use the host's tool-discovery refresh and collect its diagnostics if the mismatch remains. That observation alone does not establish whether the cause is cached metadata, host policy, or another connector restriction. Installing a new server binary does not prove that the host refreshed its catalog.

Verify an import with a real download URL and check the saved byte count and SHA-256. Generic HTTP upload/download success proves the transfer engine separately. Host download UI requires its own client test. MCP resource embedding is limited to 32 MiB; larger exports use the HTTP transfer URL and remain subject to host and proxy limits.

## Local Skills

Set `skills_roots` to an ordered array of absolute directories. If the array is omitted or empty, `skills_root` supplies a legacy single root. Each root uses this layout:

```text
skills/
  example-skill/
    SKILL.md
    references/
      details.md
```

Discovery examines immediate child directories that contain `SKILL.md`. The directory name is the Skill identifier. YAML frontmatter supplies its `description`. Use `skills action=list` to filter the catalogue by a case-insensitive substring. Use `skills action=read` with `name` and an optional Skill-relative `resource` to read the body or supporting documents. The configured byte budget governs text reads. Set `offset` and a positive `max_lines` for a shorter page. A continuation marker indicates more lines, and a single line over budget returns an error. Support file discovery uses the remaining text budget. Resource paths and resolved symlinks stay inside the selected Skill directory.

The first eligible package with a given name wins in both the catalogue and reads. A directory alias is eligible when it resolves inside its Skill root. Support files come from the selected package. An empty readable root contributes no entries. An unreadable root reports an error when it prevents AMG from determining precedence. Without either setting, AMG reports that Skills are unconfigured.

## Explicit upstream MCP servers

You can list HTTP sources directly in the AMG config:

```json
{
  "mcp_servers": [
    {"name": "workspace_tools", "url": "https://tools.example.com/mcp", "bearer_token_env": "WORKSPACE_TOOLS_TOKEN"},
    {"name": "local_tools", "url": "http://127.0.0.1:9300/mcp"}
  ]
}
```

Use either this list or `agentgateway_admin_url`. The source name starts with a letter or digit and then uses ASCII letters, digits, `_`, or `-`. Names must be unique ignoring case. Select a source by its exact name as shown by `mcp(action=sources)`. Use HTTPS or HTTP with a literal loopback IP such as `127.0.0.1` or `[::1]`. User information, query strings, and fragments are rejected.

For an authenticated source, set the named environment variable in the AMG process. AMG reads it when connecting to that source. An unset, empty or invalid token fails that source without contacting its URL. The SDK makes direct Streamable HTTP requests with redirects disabled. Listing sources does not contact them. Other sources remain usable if a source is offline or has an invalid credential.

## AgentGateway native Admin API contract

`agentgateway_admin_url` is an optional HTTP(S) URL pointing to AgentGateway's native Admin API config dump (for example `http://127.0.0.1:19091/config_dump`). AMG queries it directly over Go's standard `net/http` client (no ambient proxy, no redirects, bounded to 4 MiB and `mcp_discovery_timeout_seconds`) with zero helper subprocesses.

Route discovery reads the `binds` array in `/config_dump`, extracts every exact `/mcp/<slug>` route path, normalizes wildcard bind addresses (`""`, `0.0.0.0`, `::`, `*`) to `127.0.0.1`, and builds `http://<host>:<port>/mcp/<slug>`. Source IDs are `<slug>` and are sorted deterministically. Source lookup accepts that ID or route name. `action=sources` and successful `action=schema` read optional `# agw-desc:` comments from `agentgateway_config_path` to populate route descriptions.

Once routes are discovered, AMG connects **directly to the selected route URL** using the official Go SDK's Streamable HTTP client (`DisableStandaloneSSE: true`) for `action=tools`, `action=schema`, and `action=call`—zero helper subprocesses are spawned anywhere in the `mcp` lifecycle.

All shared MCP discovery and invocation flows are actions on the single `mcp` tool (there are no separate per-action wrapper tools):

1. `mcp action=sources` lists entries from `mcp_servers` or the current AgentGateway config dump without initializing target modules. A query matches source names, IDs and available descriptions literally. An omitted `toolCount` means the count is unknown.
2. `mcp action=tools` with `source` and no `query` queries that route directly over Streamable HTTP and returns tool summaries including a compact, bounded `params` signature (for example `query: string*, limit?: int`) so simple calls can proceed immediately. A query filters names and descriptions literally. Only that module is enumerated; unrelated slow or broken modules are not touched. All summaries are returned by default; an explicit positive `limit` narrows results. `total` describes matches before that limit, not the health of other modules.
3. `mcp action=schema` queries the selected route directly over Streamable HTTP for one `tool` when its full exact schema is needed. It validates the returned tool identity and non-null `inputSchema`, preserving upstream `annotations`, `_meta`, and extra fields. A compact `params` signature is a summary, never a substitute for the exact schema on complex arguments.
4. `mcp action=call` invokes a known source/tool directly without a catalog preflight. Its SDK connection preserves native MCP result blocks, `isError`, structured content and result metadata.

AMG reads live tool schemas on demand and reads the AgentGateway route inventory on each discovery request. Changes to the explicit `mcp_servers` list take effect at restart. Refresh your client's tool catalogue to incorporate server changes into an existing conversation.

Unscoped `mcp action=tools` with a literal `query` and no `source` remains an optional name/description fallback for an unknown module. It is not semantic routing and is not the default. This fallback scans live routes directly over Streamable HTTP with the hot-adjustable `mcp_scan_workers` and `mcp_discovery_timeout_seconds` resource bounds. Route discovery is an additional operation, not part of a total method latency guarantee. Omitted/zero `limit` returns all matches; a positive value narrows the result. Negative values are rejected. `score` is a compatibility field, not a relevance estimate.

Partial fallback results set `incomplete: true`, `unavailableSources`, and safe per-source `sourceFailures` for this request. Empty catalogs are distinct from failed reads. Results are not retained for later requests, so failed or removed modules cannot reappear from an old index; `stale` remains false or omitted. Upstream errors do not establish the cause or health of other modules. Selected-module failures return an error for that module and do not launch a global search.

Directory listing and exact schema retrieval paginate `tools/list` directly over Streamable HTTP under `mcp_discovery_timeout_seconds`, up to 50 pages per route. Exact schema retrieval stops when it finds the selected tool and a non-null input schema. `mcp action=call` connects under `command_timeout_seconds` and returns native MCP content blocks, structured results, and metadata. Only explicit sources with `bearer_token_env` receive an upstream Authorization header.

If both source settings are empty, `mcp` reports that no upstream sources are configured. Workspace tools remain available. Legacy `shared_mcp_bin` keys in older configs are ignored on load and removed on the next `settings` save.

## Task continuity and memory

AMG does not store server-side task plans, notes, or review checkpoints. For durable long-term memory, read the long-term archive configured by the deployment when one exists; the location is a deployment choice rather than a fixed path, and an [IWE](https://github.com/iwe-org/iwe) Markdown knowledge graph or an Obsidian vault is one example. AMG bundles no memory service and exposes no memory route. The former MemOS recall layer was retired on 2026-11-19, so `/mcp/memos` is gone by design and is not a fallback.

Shell sessions have their own handles and lifecycle and end on server restart. Stateful Shell handles belong to the MCP session; stateless continuation relies on an unpredictable 46-bit numeric handle.

## Concurrent agents on one server

Give every agent that edits the same repository its own `git worktree` checkout:

```sh
git -C /path/to/repository worktree add /path/to/worktrees/agent-task-a -b task/agent-a
```

Pass that checkout path as the `workdir` argument of `shell`, or as the `directory` argument of `brief`. Relative paths are resolved against `default_workdir`, and `work_root` stays the access boundary. Keep shared production services, deployment switches, and configuration files single-writer; an isolated worktree does not isolate a shared service.

## Reconnection and bounded inspection

If a client loses its tool list, reconnect that client and initialize/list again. AMG serves the current catalog on the new connection; it cannot replace the client's stored UI context. Reconnection does not replay a previous tool call. After a lost write response, inspect the affected state before deciding whether another write is needed.

Independent read-only checks may be grouped by a client's existing parallel-call support with a bounded fan-out. Keep writes and dependent operations ordered. AMG does not add a batch tool, reconnect daemon, heartbeat, route-purpose map or shared-MCP tool catalog cache. Module purpose is passed through only when supplied by the shared owner; compact tool summaries remain the default before loading a selected exact schema.
