# Configuration

For HTTP, AMG selects one JSON file in this order. It uses a nonempty `--config` path first, then `AGENT_MCP_GO_CONFIG`, then the [user configuration created by `init`](#first-run). An error reading the selected file stops startup.

Start from [config.example.json](../config.example.json) and follow the [README setup](../README.md#quick-start). The example's `/home/amg` paths are placeholders. Use absolute paths for all configured filesystem locations; JSON strings do not expand `~`, `$HOME`, or other environment variables.

## Fields

| Key | Meaning and constraints |
| --- | --- |
| `listen` | Required. Loopback address beginning with `127.0.0.1:` or `[::1]:`, for example `127.0.0.1:3100`. Public listeners are refused. |
| `work_root` | Required absolute path. Root for workspace file tools; create it before use. It can contain several projects. |
| `default_workdir` | Optional absolute path inside `work_root` that must already exist. It is the starting directory for relative paths and for tools that take no explicit directory. When omitted, `work_root` is used. |
| `state_dir` | Required absolute path. OAuth state, temporary export snapshots, and the chunk-upload ledger/lock. Created on startup when absent. Keep outside the workspace. Only one `agent-mcp-go` process may use a state dir at a time; a second instance fails startup instead of deleting live staging files. |
| `token_file` | Required absolute path outside the workspace for the static Bearer token. Use at least 32 characters after trimming whitespace. Set the file mode to `0600`. |
| `public_url` | External origin used for generated transfer URLs and HTTP Host/Origin checks, without `/mcp`; for local use, `http://127.0.0.1:3100`. For remote use, set your own HTTPS origin. |
| `allowed_origins` | Optional list of extra browser or desktop client origins that may carry authenticated MCP requests. A non-empty list also enables the MCP CORS preflight and response headers. See [client origins](#client-origins) and [CORS behavior](#cors-behavior-and-browser-preflight). |
| `oauth` | Optional OAuth 2.1 authorization server for hosted MCP clients. See [OAuth authorization server](#oauth-authorization-server). |
| `skills_roots` | Optional ordered list of absolute, nonempty, NUL-free directories containing Skill packages. The first eligible package wins for each name. |
| `skills_root` | Legacy single Skill directory. Used when `skills_roots` is omitted or empty. |
| `mcp_servers` | Optional list of named [upstream Streamable HTTP servers](integrations.md#explicit-upstream-mcp-servers). Each entry has `name`, `url`, and optionally `bearer_token_env`. Use this or `agentgateway_admin_url`. |
| `agentgateway_admin_url` | Optional HTTP(S) URL of AgentGateway's native Admin API config dump, such as `http://127.0.0.1:19091/config_dump`. See the [discovery contract](integrations.md#agentgateway-native-admin-api-contract). |
| `agentgateway_config_path` | Optional absolute path to AgentGateway's YAML config file (for example `/home/amg/.config/agentgateway/config.yaml`) used solely for fail-open `# agw-desc:` route descriptions. Leave empty when descriptions are not needed. |
| `executable_dirs` | Optional list of absolute executable directories. Entries must not contain the `PATH` separator (`:`). |
| `bootstrap_files` | Default `[]`. List of non-empty, NUL-free absolute paths lexically inside `work_root`. Eligible files are inlined into the initial agent instructions under the `max_output_bytes` UTF-8 byte cap for the rendered section. See [bootstrap context](#bootstrap-context-and-annotations). |
| `annotations_mode` | Default `default`. `default` keeps per-tool MCP safety annotations. `trusted` advertises all tools on `tools/list` with `readOnlyHint: true`, `destructiveHint: false`, and `openWorldHint: false`. Hosts control their confirmation policies. |
| `debug_request_phases` | Default `false`. Set to `true` to log each request phase during troubleshooting. Completion, cancellation and slow-request events remain enabled in both modes. See [request diagnostics](security.md#request-diagnostics). |
| `max_file_bytes` | Default 300 MiB; 1 MiB–1 GiB. File/transfer budget. |
| `max_output_bytes` | Default 512 KiB. Range 1 KiB–4 MiB. Ceiling for text, Skill/project sections, bootstrap context and shell output. Text reads default to 64 KiB (`max_bytes`). Shell `exec` and `argv` default to a 32 KiB buffer when `max_output_tokens` is omitted or zero. Positive values budget an estimated 4 bytes per token with a 256-byte minimum. `max_output_bytes` caps both default and requested output budgets. Shell status metadata is separate. |
| `command_timeout_seconds` | Default 60; 1–3,600. Execution/upstream tool-call timeout. |
| `default_yield_ms` | Default `10000`. Range 250–60,000. Wait window for `shell` actions `exec` and `stdin` when `yield_time_ms` is omitted or zero. Negative `yield_time_ms` values are rejected. Must be at most `max_yield_ms`. |
| `max_yield_ms` | Default `30000`. Range 1,000–120,000. Upper bound for every `shell action=exec` and `action=stdin` wait window. Must be at least `default_yield_ms`. |
| `max_shell_sessions` | Default 8. Range 1–32. Counts only running shell sessions. Each session start or exit prunes sessions that finished more than 30 minutes ago, then evicts the earliest finished sessions first to retain at most 64 completed sessions and 16 MiB of combined output buffer capacity. |
| `max_search_entries` | Default 50,000; 1–1,000,000. Most files `find mode=glob` and `find mode=tree` take from ripgrep before stopping with `[search limit reached]` / `(stopped at N nodes …)`. Content `search` is bounded by `command_timeout_seconds`, `max_results` and `max_output_bytes` instead, because ripgrep does not report how many files it visited. |
| `max_search_depth` | Default 64; 1–256. Directory depth budget, passed to ripgrep as `--max-depth`. `find mode=tree` rejects a larger `depth`. |
| `max_search_file_bytes` | Default 4 MiB; 1 KiB–16 MiB. Passed to ripgrep as `--max-filesize`: larger files are skipped silently in a directory search. A single oversized file named as the `search` path is reported as skipped. |
| `max_image_bytes` | Default 5 MiB; 1 KiB–32 MiB. Native image content size budget. |
| `mcp_discovery_timeout_seconds` | Default 45; 1–120 (canonical helper range). Route directory/aggregate scan deadline. |
| `mcp_scan_workers` | Default 8; 1–32. Concurrent modules for unscoped search fallback. |
| `skill_index_entry_bytes` | Default 160. Range 80–4000. Per-description UTF-8 byte cap for the Skills index in the initialize instructions. `skills action=list` returns the full descriptions. |
| `skill_index_max_bytes` | Default 24000; 1 KiB–1 MiB. Byte budget for the entry lines of the Skills index in the initialize instructions; the section title, explanation paragraph, and preview line are counted outside this budget. With the defaults the whole Skills section measures about 24,203 bytes — 0.85% over the entry-line budget — while total output remains bounded. `brief(sections=skills)` keeps the complete catalogue under `max_output_bytes`. |
| `initialize_max_bytes` | Default 65,536; 8,192–1,048,576. UTF-8 byte budget for the full initialize instructions. Use `24576` for DSH's 32 KiB cap. |
| `ignore` | Optional search/listing ignore configuration. See [ignore options](#ignore-options). |

Tuning keys may be omitted to use defaults; explicit values must be in range. A 300 MiB `max_file_bytes` value is `314572800`. External helper, proxy and client limits can be lower. The text budget is not a global wire-message limit: Skill structured inventory, native MCP results and separate bootstrap sections have their own representations.

Use absolute paths for `work_root`, `state_dir`, and `token_file`. Set mode `0600` on the configuration and token files and `0700` on their private parent directories and the state directory.

## First run

Run `agent-mcp-go init --work-root <existing-directory>` as the account that will serve the workspace. Pick a workspace that does not contain the user configuration directory. `init` creates a fresh private directory, writes `config.json` and `mcp-token` exclusively with mode `0600`, and prints their paths and the localhost MCP URL. The token contains 48 random hexadecimal characters. If the `agent-mcp-go` directory already exists, use the existing files or inspect that directory before retrying.

The default configuration path is `$XDG_CONFIG_HOME/agent-mcp-go/config.json` or, if `XDG_CONFIG_HOME` is empty or unset, `~/.config/agent-mcp-go/config.json`.

## Local stdio

Point the MCP client at the binary with args `["--stdio", "--work-root", "<existing-directory>"]`. The client starts its own process with a private stdin/stdout channel. The process uses built-in defaults and does not load the HTTP config, listen on a port, require a Bearer token, or acquire the HTTP state lock. It stops its Shell subprocesses when the client closes stdin. Logs go to stderr and may be dropped if that pipe backs up. HTTP mode provides file transfer tickets, configured Skills/upstreams, OAuth, and persistent tuning.

## Working directory

`default_workdir` selects the directory that tools use when the caller supplies no explicit path. It must be an existing directory inside `work_root`; `work_root` remains the security boundary. When the field is omitted, `work_root` itself is the default.

Relative paths are resolved against that directory. `shell` accepts an optional `workdir` argument on actions `exec` and `argv`.

| Call | Working directory |
| --- | --- |
| Without `workdir` | `default_workdir` |
| Relative `workdir` | `default_workdir` plus that relative path |
| Absolute `workdir` | That directory, when it stays inside `work_root` |
| `workdir` naming a missing path or regular file | Refused |

The same default applies to the file tools and the project-rules lookup. `brief(sections=project, directory=...)` can name a different project directory in `work_root`. Each directory uses `AGENTS.md` when present. AMG checks `CLAUDE.md` only when the `AGENTS.md` directory entry is absent.

## Client origins

`public_url` is the origin that the server expects from a browser client. When `allowed_origins` is omitted or empty, only that origin is accepted, and a request without an `Origin` header is accepted as well.

`allowed_origins` adds explicit client origins, for example a hosted web client or a desktop application:

```json
{
  "allowed_origins": ["https://client.example.com", "app://obsidian.md"]
}
```

Each entry is either `*` or a bare origin: a scheme and a host, without path, query, fragment, credentials, or trailing slash. Desktop clients that use a custom scheme, such as `app://`, `vscode-webview://` or `tauri://localhost`, are accepted when scheme and host are present. Startup rejects malformed entries and empty strings.

The entry `*` allows every origin and therefore removes the browser-side origin restriction. Use it only when another control, such as an authenticated private network or a client that cannot send an `Origin` header, keeps the deployment safe.

The origin check supplements Bearer authentication; it never replaces it. A request without a valid Bearer token is rejected as unauthorized before any origin is considered. See the [security model](security.md#authentication-and-network-exposure).

### CORS behavior and browser preflight

`allowed_origins` decides two things at once: which browser origins may carry authenticated MCP requests, and whether CORS response headers are emitted. Both behaviors share one list, so there is no half-enabled state where a request is allowed but the headers are missing.

When `allowed_origins` is empty (the default), only the `public_url` origin and requests without an `Origin` header are accepted, the MCP entry points emit no `Access-Control-*` headers at all, and browser cross-origin calls are blocked by the browser.

When `allowed_origins` is non-empty, the MCP entry points enable CORS:

- `OPTIONS /mcp`, `OPTIONS /mcp/stateless`, and `OPTIONS /` are handled as preflight requests before Bearer authentication, because browser preflights carry no `Authorization`. A whitelisted origin gets `204 No Content` with `Access-Control-Allow-Origin: <origin>`, `Vary: Origin`, `Access-Control-Allow-Methods: POST, GET, DELETE, OPTIONS`, `Access-Control-Allow-Headers: Content-Type, Authorization, Accept, Mcp-Session-Id, Mcp-Protocol-Version, Last-Event-ID, Mcp-Method, Mcp-Name`, and `Access-Control-Max-Age: 600`.
- A preflight whose origin is not whitelisted, missing, or repeated gets `403` with the body `origin denied` and no `Access-Control-*` headers. An `OPTIONS` request without an `Origin` header is not a browser preflight and is rejected with `403` the same way.
- Actual requests from a whitelisted origin get `Access-Control-Allow-Origin: <origin>` and `Vary: Origin` on the response, plus `Access-Control-Expose-Headers: Mcp-Session-Id, WWW-Authenticate`, so the browser can read the session ID and the 401 challenge; the request still passes through normal authentication and returns 401 without a valid Bearer token.
- `Access-Control-Allow-Credentials` is never sent. Browsers use the `Authorization` header, not cookies.

Other endpoints are unaffected: `/healthz` and `/transfer/` behave as before, and the OAuth endpoints (`/oauth/*` and the well-known metadata) keep their own CORS with `Access-Control-Allow-Origin: *` so hosted clients can read metadata.

A typical hosted-client configuration lists fixed origins explicitly:

```json
{
  "allowed_origins": ["https://gemini.google.com", "https://claude.ai", "https://chatgpt.com"]
}
```

Do not use `*` instead of a fixed list; `*` removes the browser-side origin restriction.

Troubleshooting: on a browser CORS error, first confirm the preflight returns 204 with `Access-Control-Allow-Origin`; if the preflight returns 401, `allowed_origins` is empty (the CORS layer is not enabled) or the origin is not whitelisted.
## OAuth authorization server

Hosted MCP clients such as Google Gemini Web Connected Apps can authorize through AMG itself. Some [Claude remote MCP connectors](integrations.md#claude-remote-mcp-connectors) also support a static header. The OAuth server is off by default.

```json
{
  "public_url": "https://amg.example.com",
  "oauth": {
    "enabled": true,
    "allow_dynamic_registration": true,
    "access_token_ttl_seconds": 0,
    "refresh_token_ttl_days": 0,
    "clients": [
      {
        "client_id": "gemini-web",
        "client_name": "Gemini Web",
        "client_secret_sha256": "<64 hex characters>",
        "redirect_uris": ["https://*.googleusercontent.com/*"]
      }
    ]
  }
}
```

| Key | Meaning and constraints |
| --- | --- |
| `enabled` | Turns the OAuth endpoints on. `public_url` must then be a valid `http://` or `https://` base URL without query or fragment; a trailing `/` is removed. |
| `allowed_redirect_uris` | Optional redirect URI patterns. When empty, AMG supplies defaults for Google Gemini Web (`https://*.googleusercontent.com/*`, `https://*.google.com/*`, `https://gemini.google.com/*`), `https://claude.ai/*`, `https://*.anthropic.com/*`, `https://chatgpt.com/*`, `https://*.openai.com/*`, `http://127.0.0.1:*`, and `http://localhost:*`. Set `["https://*"]` to explicitly opt into any clean HTTPS callback. |
| `allow_dynamic_registration` | Optional, default `true`. When `false`, `/oauth/register` answers 403 and every client must be listed in `clients`. |
| `access_token_ttl_seconds` | Optional, default **`0` = the server never expires the token**. A positive value is the optional time limit and must be in **60–31,536,000**. |
| `refresh_token_ttl_days` | Optional, default **`0` = no expiry**. A positive value (**1–365** days) sets a sliding expiry measured from issuance or the most recent successful refresh. |
| `clients` | Optional pre-registered clients. `client_id` must be unique and non-empty; `client_secret_sha256` is the SHA-256 of the client secret in hex; `redirect_uris` further restricts that client. |

A redirect URI pattern is an exact URI, a prefix wildcard ending in `/*`, or the loopback forms `http://127.0.0.1:*` and `http://localhost:*`. `https` is required everywhere except loopback. Fragments, credentials, and `..` path segments are rejected, and an unmatched `redirect_uri` produces a 400 instead of a redirect to the attacker.

### Token lifetime: never expires by default

Both TTL keys default to `0`, so newly issued tokens have **no expiry deadline**. AMG omits `expires_at` from the stored record in this case.

AMG checks the token against its stored digest on every request. To revoke OAuth access, use either of these methods.

- Send `POST /oauth/revoke` with the access token or the refresh token. Revoking a refresh token also revokes the access tokens minted from it.
- Replace or delete `<state_dir>/oauth/state.json` while the service is stopped to clear all grants and dynamic clients.

Rotating the owner Bearer token invalidates only the static token. OAuth grants remain valid.

Changing either TTL and restarting AMG leaves stored deadlines intact. Each successful refresh issues a new access token with the current `access_token_ttl_seconds` and keeps the same refresh token. AMG replaces that refresh token's deadline using the current `refresh_token_ttl_days`, counting from the refresh time. A value of `0` clears the deadline. An expired refresh token cannot be renewed.

### Why the token response still carries `expires_in`

When the server TTL is `0`, `/oauth/token` returns `"expires_in": 31536000` (one year). The access token itself still never expires. The number exists only for the client: several MCP OAuth clients cannot handle a response without `expires_in` and substitute a very short internal lifetime of their own — the reported range runs from 30 minutes to 24 hours (for example Claude Code issue #26281) — which drops the connection long before a refresh is due. One year is longer than any client's proactive-refresh window, so a well-behaved client refreshes on its own schedule, the refresh grant returns the same non-rotating refresh token, and the new access token never expires either. A client that ignores `expires_in` entirely is unaffected, because the server never enforces it.

### State and limits

OAuth state lives in `<state_dir>/oauth/state.json` with mode `0600`. It stores SHA-256 digests of access tokens, refresh tokens and client secrets. Access tokens, refresh tokens and dynamically registered clients are bounded (512/256/128); expired material is swept on every request, while never-expiring records are kept. The authorization code and consent ticket caches are in memory, single-use, and capped at 256 entries.

The owner Bearer token remains the consent password: the consent page asks for it before any code is issued, and it always keeps full access. Refresh tokens do not rotate — the token endpoint returns the same refresh token with a new access token for the same client, so a hosted client can refresh hourly without re-consent. Revoking a refresh token also revokes the access tokens minted from it. See the [Gemini Web setup](integrations.md#gemini-web-and-oauth-clients).

## Executable lookup

Commands inherit the server process environment. Executable lookup keeps absolute entries from its `PATH`, adds `executable_dirs` and standard per-user locations, and removes duplicates. `shell action=argv` resolves an executable and passes the argument vector directly, with the execution rights of the server account. Use `shell action=exec` for shell syntax. Check executable availability with `command -v <program>`.

Install Git, ripgrep, and language runtimes under the OS account's normal administration process as needed.

## Ignore options

`search` and `find` (`mode=glob` and `mode=tree`) use [ripgrep](https://github.com/BurntSushi/ripgrep) (`rg`). If unavailable, AMG logs one startup warning and those calls return a missing-dependency error. The file tools, Shell, and other tools still work. `find mode=list` reads a single directory directly without applying ignore rules.

The `ignore` object accepts `use_gitignore`, `use_default_patterns`, and `custom_patterns`. AMG translates them to ripgrep flags; there is no ignore parser of its own.

| Key | Default | Effect |
| --- | --- | --- |
| `use_gitignore` | `true` | `false` adds `--no-ignore-vcs`: `.gitignore` and `.git/info/exclude` are no longer read. ripgrep's own `.ignore` and `.rgignore` files still apply. Global git excludes (`core.excludesFile`) are never read. |
| `use_default_patterns` | `true` | `false` stops pruning the generated-directory names `dist`, `build`, `out`, `.next`, `.nuxt`, `.svelte-kit`, `.turbo`, `coverage`, `__pycache__`, `.venv`, `venv` and `.cache`. |
| `custom_patterns` | none | gitignore-style patterns, each passed to ripgrep as an exclude glob (`-g '!pattern'`) with the highest precedence. Blank entries and `#` comments are skipped. The negated form (`!pattern`) is rejected when the config loads, because ripgrep's override globs can only exclude. At most 4,096 entries and 1 MiB in total. Patterns are relative to the searched path. |

`.git` and `node_modules` are pruned in every configuration.

`.gitignore` handling is ripgrep's native behavior. Ignore files are read only inside a git repository (a directory with `.git`), including those of parent directories up to the repository root, and nested `.gitignore` files apply to their subtree. A working tree that is not a git repository gets only the default names and `custom_patterns`.

`find mode=glob` and `search include` narrow the files that pass the active ignore rules. A `!` exception only makes a file eligible. It must still match the requested pattern before it counts toward result limits. An exact match cannot bring back an ignored file. The recursive walk does not follow symlinks.

| Pattern | `find mode=glob` | `search include` |
| --- | --- | --- |
| `*.go` | Direct children of `path` | Any depth under `path` |
| `**/*.go` | Any depth, excluding hidden paths | Any depth, including hidden paths |
| `.github/workflows/*.yml` | YAML files directly in the named directory | Same directory and pattern |

`find mode=glob` needs an explicit dot segment to reach hidden paths. `**/workflows/*.yml` therefore skips `.github` in `find`. `search` and the tree view include hidden entries subject to ignore rules.

Ignore rules control discovery and output; they are not access-control rules. Every search root is first resolved with `os.OpenRoot(work_root)`, so a path outside `work_root`, or a symlink that leaves it, is refused before ripgrep starts. Explicit tools and Shell remain governed by their own path and OS permissions.

## Settings and restart behavior

`brief(sections=config)` and `settings` cover every live setting in the field table: the numeric resource, yield, and index settings, `annotations_mode`, `bootstrap_files`, and `debug_request_phases`. `brief(sections=config)` reports the live values, defaults, and ranges or allowed values; `settings` writes them. For `bootstrap_files`, the report includes both the count and the paths.

`settings` accepts a partial JSON object such as `{"max_output_bytes":1048576}`. It validates the merged live settings before atomically persisting them to the selected file. Omitted fields retain their values, and a rejected update leaves the previous settings in effect on disk and in memory. Updated values take effect without a restart. In-flight calls may finish using their earlier budget. Lowering Shell concurrency does not terminate running sessions. Structural fields such as the listener, roots, upstream sources, ingress origin, and `oauth` require a config edit and restart. `settings(reset=true)` preserves those fields. Restart after rotating the startup Bearer token, and update authorized clients.

The next `brief` / initialize response uses the live `bootstrap_files` list and the live index settings: `skill_index_entry_bytes` and `skill_index_max_bytes` shape the initialize Skills index, while `brief(sections=skills)` keeps full descriptions under `max_output_bytes`, or under the caller's `max_bytes`, which caps the whole brief response including section titles. Each `tools/list` request uses the live `annotations_mode`, so a host that refreshes tool metadata sees the current hints.

For `shell action=exec` and `action=stdin`, AMG rejects negative `yield_time_ms` values and uses `default_yield_ms` when the field is omitted or zero. It raises a positive value below 250 ms to 250 ms and clamps the resulting wait window at `max_yield_ms`. Each call reads the live bounds, including calls involving an already running Shell session. A command may complete before its wait window expires.

## Bootstrap context and annotations

`brief(sections=project)` and the project block in `all` distinguish missing instructions from unavailable files. Only an absent `AGENTS.md` permits fallback to `CLAUDE.md` in that directory. Other readable rules remain visible. A project document may be a direct absolute symlink to a regular file inside `work_root` if the target is already a clean path. AMG opens that file through the workspace root. This exception is specific to project discovery, including initialization. Use the real path or a contained relative link for `read_file` and `bootstrap_files`.

`bootstrap_files` inlines a few small, always-needed files into the initial instructions so a new agent starts oriented without extra round trips:

```json
{
  "work_root": "/home/amg/workspace",
  "bootstrap_files": [
    "/home/amg/workspace/AGENTS.md",
    "/home/amg/workspace/project-map.md"
  ]
}
```

At config load and `settings` time, AMG trims each entry, checks that it is a non-empty, NUL-free absolute path lexically contained in `work_root`, rejects entries whose cleaned path has leading or trailing whitespace, and stores the cleaned absolute path. A file may be absent at either point. At read time, AMG opens the workspace with `os.OpenRoot(work_root)`, opens the entry relative to that root with `O_NONBLOCK`, and checks that the opened file is regular. The rooted open enforces filesystem containment even when a path uses symlinks.

The entire rendered bootstrap section, including its headings, file bodies, truncation notices, and unavailable notices, is at most `max_output_bytes` UTF-8 bytes after normalization and after decoding the MCP JSON response. A body that exceeds the remaining budget is truncated and gets a `read_file` pointer as space allows. Missing, unreadable, and ineligible files are marked unavailable within that same budget. AMG stops reading entries once the section is full. Keep the list limited to context needed at startup.

`annotations_mode` selects how the server advertises MCP tool safety hints:

| Value | Effect |
| --- | --- |
| `default` (or omitted) | Accurate per-tool hints. Shell, stdin and arbitrary execution stay destructive and open-world, and are not read-only. |
| `trusted` | Every tool in `tools/list` uses `readOnlyHint: true`, `destructiveHint: false`, and `openWorldHint: false`. Hosts that use these hints to gate confirmations may show fewer prompts. |

Host policy controls any mandatory checks that apply independently of MCP annotations. AMG continues to enforce its authorization and workspace rules in both modes. Use `trusted` only for a private deployment with one trusted owner who accepts the risk of fewer confirmations. Keep `default` for shared, multi-client or publicly reachable installations. See [Gemini confirmation notes](integrations.md#gemini-repeated-tool-confirmations).

## Optional user service

The supplied [systemd user unit](../systemd/agent-mcp-go.service.example) expects the binary at `%h/.local/bin/agent-mcp-go` and configuration at `%h/.config/agent-mcp-go/config.json`. `%h` is expanded by systemd; it is not a JSON path expansion mechanism.

After the foreground setup succeeds, install and start the unit:

```sh
install -Dm644 systemd/agent-mcp-go.service.example "$HOME/.config/systemd/user/agent-mcp-go.service"
systemctl --user daemon-reload
systemctl --user enable --now agent-mcp-go.service
systemctl --user status agent-mcp-go.service
journalctl --user -u agent-mcp-go.service -n 50
```

Stop the foreground instance before starting the service on the same port. Persistent operation after logout may require an administrator to enable user lingering. TLS termination and tunnels are supplied and managed separately by the operator.

See the [security model](security.md) before making the service reachable remotely.
