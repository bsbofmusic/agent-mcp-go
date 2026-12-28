# Changelog

## 5.0.1

- `find` and `search` now apply the requested glob to files restored by ignore exceptions before counting results. For example, `.github/**` no longer returns unrelated files that a repository explicitly includes.
- `search` preserves earlier matches when a later line exceeds the output budget. With `files_only`, only the file names count toward that budget. Interrupted searches report cancellation or timeout, and regex errors describe the supported syntax.
- `brief` and initialization can read a project rules file through a direct absolute symlink to a regular file inside the workspace. Unreadable rules are reported separately from missing ones. An unreadable `AGENTS.md` still prevents fallback to `CLAUDE.md` in that directory.
- `shell(action=stop)` reports the command's actual exit status once it finishes and leaves unread output available for the next poll. `read_file` distinguishes an empty file from an offset at or beyond the end. File and directory errors include the requested workspace path.
- Existing Linux installations can keep their configuration and state. Finish active commands and transfers before restarting AMG.

## 5.0.0

- **Server platform change.** AMG now ships for Linux amd64 and arm64 only. Windows and macOS server builds, the Homebrew formula and the Scoop manifest end with [v4.4.3](https://github.com/bsbofmusic/agent-mcp-go/releases/tag/v4.4.3). Remote MCP clients on any OS can keep connecting to a Linux server over HTTP.
- **Upgrading on Linux.** Keep your existing configuration, token and state directory. Finish active Shell commands and transfers before restarting the service. The 10 HTTP tools and 6 stdio tools keep their names and schemas.
- Tool handlers return native MCP Go SDK content, removing a JSON round trip. Failed commands retain structured results. When a command times out, its Shell receipt now preserves the termination status even if the command printed a line beginning with `context=`.
- Skills discovery reuses the open directory for cache checks and catalogue reads. This removes a redundant scan and keeps cache entries tied to the correct directory if a Skills root is renamed or replaced.

## 4.4.3

- Enable `modelcontextprotocol/go-sdk`'s native `AllowMissingExpiration` option on bearer-token authentication and return zero `TokenInfo.Expiration` for the static owner token and never-expiring OAuth access tokens instead of synthesizing a rolling 24-hour window.
- Positive-TTL OAuth access tokens still pass their exact `ExpiresAt` to the SDK middleware and are rejected strictly at expiry by the OAuth store even within the SDK's 30-second `ClockSkew` window. The client-facing `expires_in` compatibility hint (`31536000`) and stored OAuth schema are unchanged.
- Expanded `oauth_lifetime_test.go` to verify zero expiration for both owner and never-expiring OAuth tokens, HTTP `403 insufficient_scope` when a never-expiring token lacks `mcp`, exact `ExpiresAt` propagation, pre-expiry HTTP `200`, and immediate HTTP `401` after expiring by 5 seconds.

## 4.4.2

- Shell retains up to 64 finished sessions and 16 MiB of output buffers. Explicit output limits have a 256-byte floor within the global ceiling. Token estimates use raw command output, and `stop` returns the session ID if the process is still exiting after 500 ms.
- A failed first upload chunk releases its staging file so clients can change `Upload-Length` or retry with PUT. Uploads distinguish invalid input (400), timeouts (408) and oversized bodies (413). MCP limits concurrent embedded file reads to four.
- `read_file` replaces malformed UTF-8 on ordinary reads and counts continuation offsets in source bytes. Directory listings tolerate disappearing files. Search reports which limit stopped the results, and `./` in a glob keeps hidden files excluded.
- Skills pages report how many entries fit. Concurrent catalogue refreshes parse outside the cache lock. Upstream discovery deduplicates tool names per source, omits transport URLs from errors and distinguishes missing input schemas from unknown tools.
- Tightened attachment address checks, local token-file reads, workspace publication and request logging. Stdio reports relay failures. Release archives now include both README images.

## 4.4.1

- Resumable uploads report the last confirmed offset when a final chunk fails verification or publication. A failed rollback retires the ticket. Failed staging-file deletions stay in the recovery ledger for the next startup.
- Startup skips missing or non-directory export paths, including symlinks and FIFOs. Exports verify directory identity, prune only expired regular snapshots and reserve space against the shared 1 GiB limit before copying.
- HTTP advertises a static export resource template. Exports up to and including 32 MiB include the same 20-minute download ticket in the text receipt and MCP resource link. Larger exports use the HTTP URL only.
- `mcp(action=tools)` retains results and reports `incomplete: true` when a cursor repeats or more pages remain after 50 requests. Exact schema lookups stop on a match and report truncation on an inconclusive search.
- Stdio uses the Go SDK's `IOTransport` without swapping process-wide streams. Simplified `brief` parsing, Skills index budgeting, workspace staging and search, and moved test helpers out of the server build.
- CI and release builds use Go 1.27.5, and `golang.org/x/sys` is now v0.51.0. Native macOS and Windows smoke tests cover transfer retries, cleanup, export capabilities and Skills cache behavior.
- The release uses the [MIT + NO CLAUDE License (MITNC-1.0)](https://github.com/bsbofmusic/agent-mcp-go/blob/v4.4.1/LICENSE). Homebrew and Scoop metadata reflect the custom license. Updated the connector guide, test prerequisites, benchmark provenance and upstream status notes.

## 4.4.0

- `edit_file(mode=batch)` validates 1–64 disjoint, unique literal edits against the original file and publishes one atomic replacement. A failed match leaves the file unchanged.
- `read_file` defaults to 64 KiB of text, reports file size on partial reads and supports `byte_offset` continuation within long lines. Use `max_bytes` for a larger page.
- `shell` keeps both ends of overflowing output (32 KiB by default). Set `max_output_tokens` on `exec` or `argv` to change the buffer size. Save full logs at the source when every byte matters.
- `search` now defaults to 50 matching lines (files for `files_only`); pass `max_results: 0` for the previous count behavior. `grouped: true` prints each path once. Existing time and byte limits remain.
- Shorter tool descriptions keep live settings available via `brief(sections=config)`. Bootstrap failures include path guidance. Configured MCP errors distinguish cancellations and timeouts without forwarding private upstream details.
- Concurrent replacements within one AMG process serialize their final check and rename. External writers still require coordination.

## 4.3.0

- **Bootstrap-first `initialize` instructions (`agent_instructions.go`):** Removed the hardcoded 2,352-character `nativeAgentBrief` boilerplate and reordered `initialize` output to `Bootstrap context` (`bootstrap_files`, e.g. `AGENTS.md`) → `Environment` → `Project instructions` → `Available Skills`. Concise operator rules and host environment now fit cleanly inside Gemini Web's exact 2,048-character `initialize.instructions` truncation cap without dropping core directives.
- **Docs (`README.md`, `README.zh-CN.md`):** Documented Gemini Web's 2,048-character `initialize.instructions` ceiling and the bootstrap-first handshake ordering.

## 4.2.0

- `init --work-root <directory>` creates a private user configuration and a random 48-character token without replacing existing files. HTTP uses `--config`, then `AGENT_MCP_GO_CONFIG`, then that user configuration.
- `--stdio --work-root <directory>` provides a local workspace over the official SDK's stdio transport. Each client can run its own process without HTTP, a token, or shared state. Closing stdin stops that process's Shell commands.
- Starting without ripgrep emits one warning. `search` and `find` tree/glob report the missing dependency when called. Directory listing and the other tools remain available.
- Configure named upstream MCP servers with `mcp_servers` as an alternative to AgentGateway discovery. Each source can read its Bearer token from a named environment variable. Failures are isolated by source.
- `skills_roots` loads packages from ordered roots, with the first eligible package winning. Existing `skills_root` configurations continue to work. Project rules use `CLAUDE.md` in a directory only when `AGENTS.md` is absent there.
- Handshake guidance uses the host shell syntax. CORS allows `Mcp-Method` and `Mcp-Name`. The first-connection guide covers DSH, Claude Code, Codex, Cursor, and Gemini Web.

## 4.1.0

- Linux amd64 and arm64 are Tier 1. macOS and Windows amd64 and arm64 are Tier 2, with platform-specific search, Skills cache, process lifecycle and file locking. The same ten MCP tools are available on all six builds.
- Release packaging builds six archives with SHA-256 checksums. Homebrew installs from the source tag and Scoop installs the Windows archive matching the machine. Both declare `ripgrep` and `git` dependencies.
- Startup takes the state directory lock before cleaning stale exports. Windows file replacements refuse ownership or ACL changes caused by staging.
- The bilingual README maps temporary adapters to upstream retirement criteria and documents platform-specific filesystem and shell behavior.

## 4.0.3

- Shared MCP tool listings and calls resolve routes from the live AgentGateway dump without reading the optional YAML descriptions. Source listings and successful schema lookups still include those descriptions.
- Exact schema lookup stops as soon as it finds the requested tool and a non-null input schema. On the three-page regression fixture, first-page lookups send one `tools/list` request, down from three. Full listings still read every page within the existing bound.
- Updated the public MCP Go SDK to v1.9.1 and JSON Schema library to v0.4.4. The SDK restores exact integer inputs written as `1.0` or `1e0` in tool requests.

## 4.0.2

Patch release tightening failed-upload cleanup bookkeeping; no tool-surface or dependency changes.

- **Failed staging cleanup (`transfer.go`, `transfer_chunk.go`):** The single-step `PUT` cleanup path now immediately removes the chunk-ledger entry after deleting its staging file, so a failed `PUT` (413, 409, or another error) cannot leave a nonexistent staging path in `transfer-chunk-ledger.json` until a later transfer. `createChunkStage` likewise removes and flushes a just-created ledger entry when its `OpenFile` fails. Failed `PUT` also clears `resource.file` after closing the staged descriptor so no closed file handle remains referenced by the ticket.
- **Tests:** `v401_regressions_test.go` adds oversized-body and destination-conflict `PUT` cases that assert both immediate ledger cleanup and cleared staged/file state.

## 4.0.1

Patch release closing three verified paper cuts without changing the 10-tool surface or adding dependencies.

- **`settings` no-op writes (`config.go`, `tools.go`):** `ConfigStore.UpdateWithChange` now compares the normalized next configuration with the live effective configuration by value (`reflect.DeepEqual`, with nil/empty list and nil/false debug-flag canonicalization). A no-op such as `{"reset": false}` or repeating a current value skips `config.json` entirely and returns `no changes:`; only a substantive change rewrites the file and returns `saved and active:`. The existing two-value `Update` signature remains as a wrapper for current callers.
- **`file_transfer` upload directory tickets (`transfer.go`):** Upload targets ending in a path separator are rejected before `filepath.Clean` can turn `newdir/` into a silent file named `newdir`. `prepare` now always `Lstat`s an existing upload destination, so an existing directory is rejected at ticket time even with `overwrite=true` instead of failing at `PUT`/`PATCH`.
- **Crash-safe chunk staging cleanup (`transfer.go`, `transfer_chunk.go`, `main.go`):** Chunk temp files remain beside the destination for same-filesystem atomic rename, while a tiny `StateDir/transfer-chunk-ledger.json` records each in-flight staging path. The ledger entry is written before staging-file creation and removed on commit, normal expiry, or closure. Startup reads only that manifest, removes prior-process `.agent-mcp-chunk-*` regular files after absolute/clean/prefix validation, and clears the manifest; no recursive workspace scan is performed. A held `StateDir/transfer-chunk-ledger.lock` makes startup reject a second instance (never deleting a live instance's staging files); corrupt manifests are quarantined, failed deletions remain recorded for retry, and recovery is idempotent.
- **Tests:** `v401_regressions_test.go` covers mtime-stable `{"reset": false}` and same-value updates, `UpdateWithChange` change reporting, trailing-separator rejection, existing-directory rejection with `overwrite` false/true, startup manifest cleanup through `newApp`, path-safety decoys, idempotent restart, and commit/expiry ledger removal.

## 4.0.0

Major small-cannon simplification & native-agent ergonomics release: retires the custom patch engine (`patch.go`) and external `shared-mcp-client` subprocess bridge, fixes text-first `shell` receipts, and makes every advertised tool schema strictly scalar and host-compatible.

### Breaking changes
- **Retired `patch.go` and `edit_file(mode=patch)` / `dry_run`:** Removed the hand-rolled `*** Begin Patch` engine (`patch.go`, ~1,060 lines) and its `patch`/`dry_run` parameters. `edit_file` now converges to two orthogonal native modes — `mode=write` (atomic whole-file write) and `mode=replace` (`path`, `old_text`, `new_text` atomic single unique-match literal replacement with pinned-parent `os.Root` confinement, leaf/parent symlink refusal, non-blocking FIFO safety, `max_file_bytes` enforcement, overlapping-match rejection, and pre-rename metadata revalidation) — cutting `edit_file`'s advertised description from 1,674 chars down to 297 chars.
- **Removed `shared_mcp_bin` subprocess bridge (`config.go`, `mcp_routes.go`):** Deleted `shared_mcp_bin` / `sharedCall` completely. Route discovery (`mcp action=sources`) now queries AgentGateway's native Admin API `/config_dump` directly over Go stdlib `net/http` via `agentgateway_admin_url` (no ambient proxy, no redirects, 4 MiB cap) with optional fail-open `agentgateway_config_path` for `# agw-desc:` comments (disposable once upstream `agentgateway#4724` lands; no heuristic backend guessing). Legacy `shared_mcp_bin` keys in older configs are cleanly ignored on load and stripped on the next `settings` save.
- **Removed redundant `shell` `mode` parameter (`tools.go`):** Removed `shell.mode` and the `action=exec, mode=argv` dual-track alias; only `action=exec|stdin|stop|argv` remain, and unknown `mode` is rejected by the strict schema.

### Ergonomics, reliability & schema hygiene
- **`shell` deterministic status tail for text-first hosts (`tool_contracts.go`):** `shell` `Content[0].Text` now appends a minimal, deterministic status tail whenever a command yields while still running (`[running session_id=<id>; poll/feed with shell(action=stdin, session_id=<id>)]`), truncates output (`[truncated]`), or exits non-zero (`[exit_code=N]` / `[exit_code=N; error=...]`). Clean exits stay noise-free, `StructuredContent["output"]` remains unmodified, and `action=argv` tails are never duplicated.
- **`mcp` direct Streamable HTTP tools/schema + compact `params` signatures (`mcp_routes.go`):** `mcp(action=tools)`, `mcp(action=schema)`, and `mcp(action=call)` all connect directly to each route over the official Go SDK `StreamableClientTransport` using the no-proxy/no-redirect HTTP client (with bounded cursor pagination and cycle protection). `SearchMatch` includes a compact, bounded `params` signature (e.g. `query: string*, limit?: int`) so common calls drop from 4 hops to 2 while keeping `action=schema` as the exact full-schema fallback. `mcp(action=sources, query=...)` filters across ID, name, and description.
- **Strictly scalar tool schemas & input validation hygiene (`tools.go`):** Unified `strictSchemaFor[T]()` strips `"null"` type unions and emits non-nullable schemas for `[]string` and `map[string]any` across `shell`, `mcp`, and `settings` (keeping pointer fields on `SettingsInput` to distinguish omitted keys from explicit `0`/`false`/`""`/`[]`), and adds `jsonschema` descriptions to all 19 hot-tunable `settings` fields. Every advertised property across all 10 tools (except the documented `file_transfer.file` string-or-object union) now carries a single scalar JSON Schema `type` (`"integer"`, `"boolean"`, `"string"`, `"array"`, or `"object"`), preventing strict hosts like Gemini Web from downgrading properties to `{}`. `find(mode=list)` now explicitly rejects `pattern` with a redirect to `mode=glob` instead of silently ignoring it.
- **Verification script default (`scripts/verify-gemini-web.sh`):** Updated default `--base-url` from `https://agent.cosymart.top` to `https://agent.keen.gold`.

## 3.0.1

Hardcore audit follow-up patch tightening boundary consistency across `file_transfer`, `settings`, `skills`, and `shell`:
- **`file_transfer` overwrite contract clarity (`tools.go`):** Document explicitly in the `overwrite` schema field that `overwrite=true` atomically replaces an existing file or leaf symlink and never follows symlinks (matching the existing `TestTransferBoundaryOverwriteReplacesLeafLink` security guarantee).
- **`settings` empty-update clarity (`tools.go`):** Calling `settings {}` with no fields now reports `no changes:` instead of `saved and active:` (matching `ConfigStore.Update`'s no-op write skip).
- **Consistent nonnegative parameter validation (`tools.go`):** Reject negative values for `skills(action=list, limit)`, `shell(action=exec|stdin, yield_time_ms)`, and `shell(action=exec, max_output_tokens)`.

## 3.0.0

Major small-cannon architecture release: resolves all P0/P1 findings from the white-box audit, retires the redundant `show_changes` (review UI) and `task_state` (scope) layers, and slims the codebase to 10 orthogonal tools across 23 cohesive Go source files (net −5,082 lines vs. `v2.2.3`).

### Breaking changes (12 → 10 orthogonal tools)
- **Removed `show_changes` (and bundled MCP Review UI / `refs/amg/review/*` / `review_baseline_*` settings):** Agents run native `git diff` and `git status` directly via `shell`. Removed `review.go`, `review_lifecycle.go`, `review_locks.go`, `assets/codexfree-review.html`, and `assets/CODEXFREE-REVIEW-LICENSE.txt`. Legacy `review_baseline_*` keys in existing `config.json` files are cleanly ignored on startup and stripped on the next `settings` write.
- **Removed `task_state` and the `scope` parameter across all tools (plus `brief` sections `saved` and `notes`):** Server-side scratch plans/notes duplicated client task checklists and external memory archives. Removed `scope_state.go` and `task_handover.go`. `brief` now defaults to `identity,project` and accepts `identity`, `skills`, `project`, `bootstrap`, `all`, or standalone `config` / `time`.
- **Removed legacy `content` alias injection in `StructuredContent`:** Tools no longer duplicate their entire text output into a synthetic `StructuredContent["content"]` field (eliminating the 3× payload copy tax). All 10 tools now return strictly schema-conformant payloads (`Content[0].Text` + native `StructuredContent`).
- **Live 10-tool surface:** `shell`, `read_file`, `edit_file`, `find`, `search`, `skills`, `mcp`, `brief`, `file_transfer`, `settings`.

### Bug fixes & security hardening (Batch 1)
- **Upstream `mcp` contract integrity (`tool_contracts.go`):** Exempted `mcp` completely from contract middleware rewriting so upstream `StructuredContent` and `Content` blocks pass through untouched. Aligned `brief` and `settings` `OutputSchema` with their runtime payloads.
- **Chunked transfer expiry renewal & race fix (`transfer.go`, `transfer_chunk.go`):** Every committed `PATCH` chunk extends the ticket expiry by `transferTicketTTL` (20 minutes), closing the loop with `v2.2.3`'s sliding idle read deadline for slow 300 MiB uploads. Fixed the race between `expireLocked` and active locked uploads via non-blocking `TryLock` + `getLocked` cleanup so active handles/temp files are never swept mid-flight or leaked.
- **Skills top-level symlink confinement & output budget (`skills.go`):** `readCanonicalSkill` now opens `os.OpenRoot(c.SkillsRoot)` followed by `skillsRoot.OpenRoot(in.Name)` to block top-level directory symlink escapes. `listCanonicalSkillsPage` strictly enforces `MaxOutputBytes` on UTF-8 boundaries.
- **Long-lived shell session buffer (`sessions.go`):** `boundedBuffer.Drain` now resets the backing buffer and truncation flag on each poll so long-running sessions do not permanently stop capturing output after 512 KiB cumulative bytes.
- **Ripgrep search & glob reliability (`search.go`):** Fixed `ctx.Err()`/`timeoutCtx.Err()` precedence over `consumeErr`, EOF partial-record handling, deferred binary-file match flushing on `end`, bounded `stderr` truncation detection (`rgFatal`), single-pass `globFiles` depth probing (`reportDepth`) without starving shallow matches, `timeoutNote` budget reservation, and `custom_patterns` glob syntax validation at config load.
- **Patch safety & parser strictness (`patch.go`):** Removed redundant `ch.source.check` during Move rollback so concurrent source changes cannot leave an orphaned destination file; rejected trailing non-whitespace content after `*** End Patch`.
- **OAuth 2.1 RFC 8707 resource validation (`oauth_handlers.go`):** Added `resource` parameter validation (`invalid_target` / `invalid_grant`) on both `authorization_code` and `refresh_token` grants.
- **Brief, instructions & handler input checks (`agent_instructions.go`, `tools.go`, `tools_exec.go`, `mcp_routes.go`):** Fixed `brief(sections="all,identity")` skipping `all`, empty `skills_root` skipping `bootstrap_files`, double `stage.Len()` budget subtraction, exact-prefix code-fence guard, `shell` `exec`/`argv` cross-field and negative/overflow timeout checks, and `mcp` negative `limit` / pre-truncation `Total`.

### Small-cannon structural slimming (Batch 2)
- **Cohesive domain layout:** Consolidated 37 non-test `.go` files (11,759 lines) into 23 cohesive files (10,150 lines): split `oauth.go` (1,735 lines) into `oauth_store.go`, `oauth_redirect.go`, and `oauth_handlers.go`; merged execution helpers into `exec_env.go`, search/ignore into `search.go`, patch into `patch.go`, tool handlers into `tools.go` / `tools_fs.go` / `tools_exec.go` / `mcp_routes.go`.
- **Unified `os.Root` staging & zero-copy patch verification (`workspace_fs.go`, `patch.go`, `host_files.go`):** Unified `atomicWorkspaceFile`, `stagePatchFile`, and `importChatGPTFile` onto `stageRootFile`; switched `patchFileRef.check` to streaming SHA-256 verification and `checkMetadata` for private staged files, removing redundant multi-MiB heap copies.
- **Zero-residue ripgrep include filters (`search.go`):** Replaced named `/tmp` include filter files with immediately unlinked Linux file descriptors passed via `cmd.ExtraFiles` (`/proc/self/fd/N`).
- **Lean instructions & single config snapshots:** Removed unused startup `buildAgentInstructions()` catalog scan; unified `AGENTS.md` renderers and UTF-8 sanitization; snapshotted `a.config.Get()` per handler.

### Dependencies & verification
- All four direct Go modules verified up to date via `go list -m -u` (`go-sdk` v1.9.0, `jsonschema-go` v0.4.3, `go.yaml.in/yaml/v3` v3.0.6, `golang.org/x/time` v0.16.0).
- Passed `gofmt`, `CGO_ENABLED=0 go vet ./...`, `CGO_ENABLED=0 go test -count=1 ./...`, `go test -race -count=1 ./...`, and dual independent read-only L2 precision audits (security/contracts + architecture/live end-to-end probe).

## 2.2.3

- **Upload read deadline now slides on progress instead of cutting off slow uploads at 90 s.** Previously `TransferManager.handler` set a single fixed 90 s absolute read deadline (`transferUploadReadTimeout`) on every `PUT` and chunked `PATCH` request. A legitimate slow 16 MiB chunk over a throttled link that kept making steady progress past 90 s (observed at 91.295 s during a 300 MiB chunked transfer) was killed with `413 chunk interrupted, oversized or empty`. Upload body reads now pass through `uploadDeadlineReader`: each `Read` that receives bytes extends the connection read deadline by an idle window of `60s` (`transferUploadIdleTimeout`), while an absolute per-request ceiling of `600s` (`transferUploadMaxDuration`, aligned below Nginx's 900 s `client_body_timeout`) still caps slow-drip resource tie-up. On a completed read (`err == nil`), the per-request read deadline is cleared (`SetReadDeadline(time.Time{})`) so keep-alive connections do not carry a stale deadline onto the next request; on any body read error (timeout, ceiling or disconnect), the handler keeps the deadline armed and sets `Connection: close` so `net/http` skips post-handler body draining and closes the stalled connection immediately while rolling back cleanly (`PATCH` truncates the staged file to `off` and keeps the ticket retryable; `PUT` removes the staged file).
- **Tests.** `transfer_deadline_test.go` exercises real TCP connections via `httptest.NewServer` to pin default timeouts (`60s` idle / `600s` max), slow continuous `PATCH` and `PUT` uploads succeeding well beyond the idle window (plus keep-alive follow-up reuse), stalled `PATCH` and `PUT` streams timing out and rolling back cleanly (with `PATCH` retry succeeding to exact SHA-256), and slow-drip `PATCH` uploads still being capped by `maxDuration`.
- **Unchanged.** The 12-tool surface, all input/output schemas, annotations, configuration defaults, 20-minute ticket lifetime, no-clobber upload rules, and log format are identical to 2.2.2.
- **Module freeze.** Four direct modules, and `go list -m -u` reports no update for any of them. Frozen snapshot: `go-sdk` v1.9.0, `jsonschema-go` v0.4.3, `go.yaml.in/yaml/v3` v3.0.6, `x/time` v0.16.0.

See [v2.2.3 release notes](docs/releases/v2.2.3.md).

## 2.2.2

- **`search(include=…)` and `find(mode=glob)` stop resurrecting `.gitignore`'d files.** ripgrep treats a positive `--glob` as an *override* that outranks `.gitignore` and `.ignore`, so `include: "*.txt"` brought back a `secret.txt` the repository had ignored — a direct breach of the `skip .gitignore'd and generated directories` contract in both tool descriptions. The caller's glob is now written to a temporary ripgrep *ignore file* (`*`, `!*/`, `!<glob>`), which ripgrep applies after `.gitignore`/`.ignore` at lower precedence: it can only narrow the walk, never re-include. A negated `--glob=!../<glob>` probe re-parses the same glob so a malformed pattern stays a loud `invalid include glob` / `invalid glob pattern` error (ripgrep reports a bad glob inside an ignore file only as a silent exit 1). `*.go` still means one level, `**/*.go` still recurses, `{a,b}` and the dot-segment rule are unchanged, and a glob containing a newline, carriage return or NUL is refused so it cannot inject extra filter rules. The filter file is created `0600`, removed on every path, and a test pins that nothing is left in `TMPDIR`.
- **`find(mode=tree)` refuses a negative `depth`.** `depth: -1` was silently rewritten to the default and returned a tree; it is now `depth must be >= 0`, matching `read_file(offset<0)` and `search(context<0)`. Omitted or `depth: 0` still means the documented default 3.
- **`file_transfer(action=import)` records the source host.** A successful import emits one `amg_file_import` line at INFO with `host`, `path` and `bytes`. The signed `download_url`, its query and the token inside it are never logged, and no domain allowlist was added: HTTPS on 443, refusal of private/loopback/link-local/metadata addresses on the dialed IP and on each redirect, and the `max_file_bytes` cap all stay as they were.
- **Unchanged on purpose.** `find(mode=list)` keeps its raw single-level listing and `search` keeps paths relative to the searched path, both as their descriptions state. The three failing checks in the review (`list_fee_jurisdictions`, `list_upc_languages`, `search_patents_global` page size) live in the `patent` shared module and belong to that module's owner, not to AMG.
- **Module freeze.** Four direct modules, and `go list -m -u` reports no update for any of them. Frozen snapshot: `go-sdk` v1.9.0, `jsonschema-go` v0.4.3, `go.yaml.in/yaml/v3` v3.0.6, `x/time` v0.16.0.

See [v2.2.2 release notes](docs/releases/v2.2.2.md).

## 2.2.1

- **YAML parsing moves to the YAML organization's `go.yaml.in/yaml/v3`.** `gopkg.in/yaml.v3` (`go-yaml/yaml`) was archived on 2025-04-01 and gets no more fixes. `go.yaml.in/yaml/v3` is the same v3 API maintained by the YAML organization, so the change is two import lines (`skills_models.go`, `skill_drift_test.go`) and `go.mod`/`go.sum`. `go.mod` no longer requires `gopkg.in/yaml.v3`, and `go mod tidy` also drops the test-only `gopkg.in/check.v1` from `go.sum`.
- **Nothing observable changes.** The tool catalogue, schemas, annotations, configuration defaults, `SKILL.md` frontmatter handling and every limit are as in 2.2.0. The newer parser carries upstream fixes that matter only for hostile input: a document that combines a `<<` merge with a sequence used as a mapping key now returns a YAML error instead of panicking the decoder (measured against both modules on a three-line document).
- **Module freeze.** Four direct modules, and `go list -m -u` reports no update for any of them. Frozen snapshot: `go-sdk` v1.9.0, `jsonschema-go` v0.4.3, `go.yaml.in/yaml/v3` v3.0.6, `x/time` v0.16.0. `go.yaml.in/yaml/v4` v4.0.0 exists (2026-11-04); it is a separate major import path that `go list -m -u` does not report, upstream keeps v3 on security fixes only, and moving to v4 is a separate decision, not part of this release.
- **README registry** names `yaml/go-yaml` (`go.yaml.in/yaml/v3`) in both languages; it still carries no version numbers.

See [v2.2.1 release notes](docs/releases/v2.2.1.md).

## 2.2.0

- **`search` and `find(mode=glob|tree)` run on ripgrep.** The Go grep engine (`fs.WalkDir` + `regexp`), the hand-written `.gitignore` parser (`ignore_rules.go`, `ignore_selection.go`) and `github.com/bmatcuk/doublestar/v4` are deleted. `search` streams `rg --json`; `find(mode=glob)` and `find(mode=tree)` read `rg --files`; `find(mode=list)` stays a plain single-level read. The `ignore` config keys now translate to ripgrep flags in `ignore_config.go`.
- **`rg` is required and there is no fallback.** `requireRipgrep` runs at start-up, a missing binary is an explicit error on every call, and the Nix package wraps `ripgrep` and `git` into the service PATH. CI installs `ripgrep` before the Go tests, which fail rather than skip without it.
- **The sandbox check stays in Go.** Every run first opens the target through `os.OpenRoot(work_root)`, hands the verified directory to the child as an open descriptor, never passes `--follow`, and passes `--no-config`. The child runs in its own process group under `command_timeout_seconds` and is killed and reaped on a cap, timeout or cancellation.
- **Logging is `log/slog`.** One JSON handler on stderr replaces `log.Printf`, `log.Fatal` and the hand-built `json.Marshal` lines. Field names of `amg_request`, `amg_review_baseline` and `amg_oauth` are unchanged; `time`, `level` and `msg` are added; the timestamp prefix is gone. The MCP SDK logger (`ServerOptions.Logger`, `StreamableHTTPOptions.Logger`) feeds the same handler at WARN and above. Tests assert that tokens, secrets, tickets and tool arguments never reach the output.
- **The unwired `TTY` field is deleted.** `CommandInput.TTY` and its guard are gone; a test pins that neither the internal input nor the `shell` schema has a `tty` property.
- **Behaviour changes.** Paths in `search` output are relative to the searched path; binary files are skipped by NUL detection, not by extension; oversized files in a directory search are skipped silently; regex is Rust regex syntax; globs and `include` are ripgrep gitignore-style globs and re-include an ignored file they name; `.gitignore` is read only inside a git repository; a tree lists only directories that hold a listed file within `depth+1` levels; `find(mode=list)` no longer filters ignored entries. Details in the release notes.
- **Breaking:** the server will not start without `rg`; a negated `ignore.custom_patterns` entry (`!pattern`) fails config validation; log lines are plain JSON without the old timestamp prefix.
- **Module freeze.** `doublestar/v4` is removed, leaving four direct modules, and `go list -m -u` reports no update for any of them. Frozen snapshot: `go-sdk` v1.9.0, `jsonschema-go` v0.4.3, `yaml.v3` v3.0.1, `x/time` v0.16.0.
- **Measured.** On `/home/agent/memory-vault` (1.9 GB, 49,511 files) under the production unit limits, `search` takes 0.18 s against 1.5 to 2.6 s, `files_only` about 1.2 s against 9.5 to 11.8 s, and `find(mode=glob)` 0.4 s against 0.9 s; `tree` is unchanged and small repositories pay a few milliseconds for the process start. The live service sits near its own `MemoryHigh`, which throttles vault-wide scans in both versions; see the release notes.

See [v2.2.0 release notes](docs/releases/v2.2.0.md).

## 2.1.0

- **`import_attachment` is removed; the surface is 12 tools.** It was the only tool declaring ChatGPT Web's `openai/fileParams`, and the owner no longer maintains that channel. File import goes through `file_transfer(action=import)`, which keeps the same file object, `staged:<name>` references, no-overwrite and SSRF rules. A new `_meta` key-set table (`v2ToolMetaKeys`) pins every tool's meta keys, so a host file parameter cannot return unnoticed. Calling `import_attachment` now fails as an unknown tool.
- **The server reports its own version.** `brief(sections=config)` starts with `version=<running version>`, and `GET /healthz` carries `X-AMG-Version`. Both read the single `version` constant that `--version` and `initialize.serverInfo.version` already use, so a client can learn the live version without `shell`.
- **The shipped Skill carries no version, tool count or retired name.** `skills/agent-mcp-go/SKILL.md` lost `metadata.version: 2.0.0` (the Agent Skills spec does not require it) and now points to `brief(sections=config)` for the version and `tools/list` for the surface. `skill_drift_test.go` fails the build if a version key, an "N tools" literal, an x.y.z version or a retired tool name comes back, or if the Skill's tool headings stop matching `tools/list`. The README install snippet resolves the newest tag through `/releases/latest` instead of naming one.
- **Eight edge cases now behave explicitly.** `read_file` refuses binary content (NUL, or more than 30% non-text control bytes in the first 8 KiB) and points to `file_transfer`; `edit_file(mode=write)` accepts `content: ""` as an empty file while an omitted field stays an error and `null` stays rejected; `task_state(action=plan)` with `plan: []` clears the plan; deleting a note answers `task-local note deleted`; `brief` rejects unknown or conflicting sections and a negative `max_bytes`; `brief` `max_bytes` caps the whole response, titles included; `find(mode=glob)` reports an invalid pattern instead of "no matches"; `show_changes` lists every changed path in the summary with or without the patch, and `since` carries an enum of `project_open` and `last_review`.
- **`file_transfer(action=import)` says what it enforces.** "Authorized file object" became the real rules: HTTPS on 443, private/loopback/link-local/metadata and other reserved addresses refused on the dialed IP and on each of at most 5 redirects, no proxy or credentials, body capped by `max_file_bytes`. No domain allowlist was added, on purpose.
- **Breaking:** `import_attachment` is gone; `brief` errors on unknown or conflicting sections; `max_bytes` caps the whole brief; an invalid glob is an error; `show_changes` rejects `since: ""`; `read_file` refuses binary files.
- **No module moved.** `go list -m -u` reports no update for the five direct modules, so `go.mod` and `go.sum` are identical to 2.0.3.

See [v2.1.0 release notes](docs/releases/v2.1.0.md).

## 2.0.3

- **OAuth tokens never expire server-side by default.** `access_token_ttl_seconds` and `refresh_token_ttl_days` now default to `0`, and `0` is a real value instead of being rewritten to 30 days / 90 days by `normalizeOAuthConfig`. A positive TTL keeps its documented range (`60–31,536,000` seconds, `1–365` days) as an optional operator limit; a value between `1` and the floor is rejected instead of silently rounded. The static owner Bearer token already had no expiry, so this removes the last deadline AMG invented for itself. Every expiry was a scheduled outage for an unattended hosted client, and a refresh grant only softens the ones a client handles correctly.
- **The zero `ExpiresAt` is the "never" sentinel for every reader.** `verifyAccessToken` accepts a record whose deadline is zero and rejects only a deadline that has passed; `refreshAccessToken` mints both tokens without a deadline; and `sweepLocked` keeps zero-expiry records instead of deleting them on the next request. The state file omits `expires_at` entirely for such a record (`json:"expires_at,omitzero"`): `omitempty` cannot omit a struct, and a written year-1 timestamp would be indistinguishable from a long-expired token. A positive expiry still serializes and round-trips exactly.
- **`go-sdk/auth` gets a usable expiration.** `auth.RequireBearerToken` rejects a zero `TokenInfo.Expiration`, so `verifyBearerToken` now reports `time.Now().Add(24 * time.Hour)` for a never-expiring OAuth token, mirroring the static owner token. The window is display-only: every request re-verifies against the stored digest, so a revoked token fails on the next call, not 24 hours later.
- **The token response keeps a long `expires_in`.** When the server TTL is `0`, `/oauth/token` returns `expires_in: 31536000` on both the authorization-code and refresh grants. The token itself still never expires. Some MCP OAuth clients cannot handle a response without that field and substitute a short internal lifetime of their own — the reported range runs 30 minutes to 24 hours (for example Claude Code issue #26281) — dropping the connection long before a refresh is due. One year is longer than any client's proactive-refresh window, so a correct client refreshes on its own schedule, receives the same non-rotating refresh token and a new never-expiring access token, and never notices a boundary. A client that ignores the field is unaffected because the server never enforces it. The constant `oauthCompatExpiresIn` carries the reason in its comment.
- **A live upgrade keeps the tokens already issued.** Records minted under the old defaults keep their absolute `ExpiresAt` and stay valid until that moment; the new default applies only to newly issued tokens, and both shapes coexist in one state file with no migration and no flag day. The production `config.json` had the old values written explicitly, so those two keys were removed to let the new default apply; the rest of the file is untouched and no live grant was disturbed.
- **Rolling back to 2.0.2 costs one re-authorization per touched grant.** 2.0.2's sweep reads a record without `expires_at` as already expired, so every grant issued or refreshed under 2.0.3 is dropped on the first request after a rollback. Grants that still carry an old absolute expiry survive. A legacy grant turns never-expiring the first time its client refreshes.
- **The never-expiring default makes revocation the security control.** `docs/security.md` now says so plainly: `/oauth/revoke`, replacing `oauth/state.json` while the service is stopped, or setting a positive TTL are the three ways to end a grant, and `oauth/state.json` must be treated as a credential store.
- **Tests.** `oauth_lifetime_test.go` covers TTL 0 surviving normalization, the sweep keeping never-expiring records ten years on, a positive TTL still expiring, repeated refreshes on a never-expiring grant, explicit revoke still killing the token and the bearer path, the state file surviving a restart unchanged, legacy positive-TTL records surviving the upgrade, the `0`/range validation matrix, `expires_at` omission versus round-trip, and the compatibility hint's length. The two existing assertions that pinned the 30-day default were updated to the new contract.
- **No module moved.** `go list -m -u` reports no update for any of the five direct modules, so `go.mod` and `go.sum` are identical to v2.0.2. Frozen snapshot: `go-sdk` v1.9.0, `jsonschema-go` v0.4.3, `doublestar/v4` v4.10.7, `yaml.v3` v3.0.1, `x/time` v0.16.0.
- Version number is `2.0.3`. The tool catalogue, every input and output schema, annotations, and the `annotations_mode` semantics are unchanged from 2.0.2.

See [v2.0.3 release notes](docs/releases/v2.0.3.md).

## 2.0.2

- **Public modules moved to their latest stable releases.** `modelcontextprotocol/go-sdk` v1.8.0 → v1.9.0, `bmatcuk/doublestar/v4` v4.10.4 → v4.10.7, `golang.org/x/time` v0.15.0 → v0.16.0; `google/jsonschema-go` v0.4.3 and `yaml.v3` v3.0.1 were already current. `go mod tidy` added no new indirect requirement, and the `go` directive moves to 1.26.0 because `x/time v0.16.0` declares it, so CI now pins 1.26.x plus 1.27.3. Frozen snapshot: `go-sdk` v1.9.0, `jsonschema-go` v0.4.3, `doublestar/v4` v4.10.7, `yaml.v3` v3.0.1, `x/time` v0.16.0.
- **A failed call keeps its receipt.** go-sdk v1.9.0 stopped attaching a handler's typed output to an `IsError` result (upstream PR #1397), and no `MCPGODEBUG` flag reverts it. AMG marks a completed non-zero exit as an error, so a failing `shell` reached the host as `{isError:true, content:[]}` — exit code, output, chunk id and the resume handle all gone. `restoreErrorOutput` re-attaches the typed output on the three `shell` return paths, and the SDK's serialized-JSON text fallback fills an empty content list. Handler errors with no output are untouched. `TestFailedShellKeepsItsReceiptOverTheWire` pins both the failing and the still-running case and fails on a plain upgrade.
- **Exact JSON numbers without breaking contract validation.** v1.9.0 decodes wire numbers as `json.Number` so integers above 2^53 stay exact; `jsonschema` treats a `json.Number` as an opaque string, so the contract test helper now mirrors the SDK's own internal conversion before validating, instead of pinning the old `float64` width.
- **Public modules are registered in both READMEs.** A new table lists the five direct Go modules with repository links and responsibilities, the native capabilities AMG consumes rather than wraps (`os.Root`, `os/exec`, the host's `git`), and the two dynamically discovered public consumers (Skills Manager, AgentGateway). Both READMEs state that `go.mod` is the only version truth and deliberately carry no version numbers; versions are recorded only at freeze points.
- **The release flow checks for public updates.** `agent-mcp-go-operations` → `references/oauth-tokens-and-release.md` gained a fixed pre-release step: run `go list -m -u`, upgrade every direct module to its latest stable version, record the snapshot, and treat a behind-schedule direct module as a release blocker. `SKILL.md` was not touched (it is near its 16 KiB ceiling).
- Version number is `2.0.2`. The tool catalogue, every input and output schema, annotations, configuration defaults and the `annotations_mode` semantics are unchanged from 2.0.1.

See [v2.0.2 release notes](docs/releases/v2.0.2.md).

## 2.0.1

- **Fix a model-facing string that named a deleted tool.** `find(mode=list)` ends a truncated listing with a hint; that hint said "use glob for a filtered view", and `glob` no longer exists, so a model that followed it got an unknown-tool error. It now says "use find with mode=glob and a pattern". One string and the version constant; the catalogue, schemas, annotations and every default are unchanged from 2.0.0. Found by an independent read-only audit of the frozen 2.0.0 tree, which otherwise passed all six checks. Published as a patch rather than moving the `v2.0.0` tag, because a published tag may already be pinned by digest.

See [v2.0.1 release notes](docs/releases/v2.0.1.md).

## 2.0.0

- **The advertised surface is now 13 tools, registered directly** (`shell`, `read_file`, `edit_file`, `find`, `search`, `show_changes`, `skills`, `mcp`, `brief`, `task_state`, `file_transfer`, `import_attachment`, `settings`) instead of 40. This is a plain registration: each tool declares its own input struct and its own handler in `tools_v2.go`, and `tools/list` renders exactly what is registered. The 40-name surface is deleted, not shadowed — `tool_projection.go`, `tools_shared.go`, the old registration shells and the old structs are gone. `tools/list` drops from 34,486 bytes to about 17 KB and the model sees one discriminator plus flat parameters per tool instead of 40 overlapping descriptions.
- **There is no dual-track surface and no runtime switch.** Both tool-surface profile keys are gone from the configuration schema, so there is no way to advertise a second catalogue; the 40 old names (`exec_command`, `apply_patch`, `get_agent_brief`, the `git_*` set, `run_command`, `clock_*`, `settings_get`, `recall`, `remember`, `update_plan`, the three `shared_mcp_*` aliases) are deleted and their capabilities live inside the 13 tools. Rolling back a release means deploying the previous binary or Nix generation, and `debug_request_phases` is now off by default.
- **`import_attachment` stays separate on purpose.** It is the only entry that declares `openai/fileParams` with a strict object schema. Merging it into `file_transfer` would recreate the union-type rejection hosts already produced once (`docs/acceptance-1.0.1.json`). It has no dependency on the OpenAI Tunnel: the handler only makes outbound HTTPS GETs to the host-supplied `download_url`.
- **Review baseline no longer serializes shell commands.** `review_lifecycle.go` used to hold the per-repository lock for the entire tool call, including `exec_command`'s 25 s yield window, so concurrent shell calls queued behind each other (16 waits of 12–29 s in two days). Long-running `shell` calls (`action=exec` / `action=argv`) now release the lock immediately after the baseline is captured; short writers (`edit_file`, `file_transfer`, `import_attachment`) keep it for the whole call so a second baseline cannot observe a half-applied change.
- **A sessionless call with no scope skips review entirely.** `captureProjectBaseline` had nowhere to write its ref in that case (`errTaskScopeRequired`), yet the lock was still taken. Gemini Web traffic was paying for a lock that protected nothing; it now takes no lock and logs no `review_locate` stage.
- **`subscriptions/listen` no longer parks for ~125 s.** The server advertised `tools.listChanged=true` implicitly (the SDK adds it whenever tools exist) while the JSON response transport cannot stream, so a client that subscribed waited until it gave up: 23 request pairs of about 125 s in two days. The capability is now explicitly `false`, `allowedSubscriptions` is empty, and the call returns immediately.
- **Initialize instructions are an inverted pyramid with one hard ceiling.** Order is now identity and environment, then AGENTS.md, then bootstrap files, then the Skills index, so a host that truncates the tail loses catalogue names rather than the rules. `initialize_max_bytes` (default 64 KiB, 8 KiB–1 MiB) is the single ceiling; the three independent budgets it replaces allowed a worst case of about 1 MiB with silent host truncation. Bootstrap keeps its own `max_output_bytes` sub-cap, and an unterminated code fence is closed before later sections.
- **Every Skill name is visible at cold start.** When the described entries hit `skill_index_max_bytes`, the index no longer stops: it appends a name-only spine for the remaining Skills (94 of them, about 2.3 KB) and says how many names the global ceiling still omitted. Before this, the index stopped at 99 of 193 in alphabetical order, so every owner from `m…` onward (`memory-vault-operations`, `qiao…`, `small-cannon-engineering`, `structured-audit-checks`, `ziwei-*`, `qimen-*`, `vps-operations-maintenance`) was invisible on a cold session.
- **`skill_index_entry_bytes` now counts bytes.** It was documented and named as bytes but truncated by rune, so a CJK description spent two to three times its budget and the section held roughly half the entries it should have.
- **`brief` can be sectioned.** `sections` (identity, skills, project, bootstrap, saved, config, notes, time) and `max_bytes` let a caller skip the 64 KB full catalogue; the saved-state block still precedes the Skills section and bootstrap still renders last.
- **New hot settings**: `initialize_max_bytes`, `debug_request_phases` (default off), `review_baseline_enabled`, and `reset`. Numeric and boolean values are validated on load and on update, so a hot update cannot introduce a state a restart would reject.
- **Journal method names are real.** `request_diagnostics.go` named only eight methods and logged everything else as `other`, which is why the 125 s cancellations could not be attributed. It now names prompts, resources subscribe/unsubscribe, completion, logging, subscriptions/listen and the notification families.
- **`edit_file` can preflight.** `mode=patch` gained `dry_run`, which validates every path, hunk, mode and budget through the same code path and returns the plan without staging or writing.
- **`skills` can be bounded.** `action=list` gained `limit` and `compact`, so the 63 KB text listing no longer has to be paid in full.
- **Fix the transfer contract text.** The upload note promised an `Upload-Complete` header the server never reads, and `docs/MAINTENANCE-LOG.md` recorded a 32 MiB chunk that the code caps at 16 MiB (`transfer_chunk.go`). The note now states the 16 MiB cap, the 409-with-authoritative-offset behaviour, and that SHA-256 is computed by the server and returned in the receipt rather than accepted from the client.
- **The repository now ships a deployment-neutral Agent Skill** at `skills/agent-mcp-go/SKILL.md` (plus `references/tool-recipes.md`). It teaches discovery-first usage — read `tools/list` and `brief(sections=config)` for the live catalogue and limits — then the merged action/mode tools, the four dynamic levers, stateless `scope` handoff and chunked transfer. It hardcodes no tool count and contains no host-specific detail, so it applies to any deployment.
- **Drop the stale CodexFree wording** from live descriptions (directory listing, glob, patch and image reads keep their behavior but lose the old tool names in their prose, as does the environment comment) while historical parity comments that explain why a default exists stay.
- Version number is `2.0.0`.

See [v2.0.0 release notes](docs/releases/v2.0.0.md).

## 1.2.5

- Add an `agent-mcp-go --version` probe. It prints one line (`agent-mcp-go 1.2.5`) and exits 0 without needing `--config` or `AGENT_MCP_GO_CONFIG`, so a deployment can confirm which binary is on disk instead of inferring it from a handshake. The string is formatted by a small `versionString()` helper over the existing `version` constant, the same one the MCP `serverInfo` and the startup log use. A `-version` spelling also works because Go's `flag` accepts one or two leading dashes. The other flags, the missing-config error, and the startup log are unchanged.
- Document the two version probes as proving different things: `--version` proves the binary on disk, `initialize.serverInfo.version` proves the running process. A restart that did not take, or a `/proc/<MainPID>/exe` ending in ` (deleted)`, now shows up as a disagreement between them.
- Correct the AMG update ownership in the operations docs. AMG still lives in the `agent-cli` profile and still runs as `agent-mcp-go.service`, but it is **not** in TG's version upgrade scope: it ships through its own direct release flow (GitHub Release → manual `version` + SRI hash pin in `host-infra/packages/agent-mcp-go.nix` → `nix build --no-write-lock-file .#agent-cli-store` → `nix profile upgrade … --all --impure` → `systemctl --user restart` from an independent unit → `--version` / `/proc/<MainPID>/exe` / `/healthz`). TG's `Nix user tools` covers only the upstream tools and neither bumps nor restarts `agent-mcp-go` or `magpie`. Because the profile also carries magpie, `nix profile rollback` must name the generation (`--to <N>`); "one generation back" can change only magpie while leaving AMG where it was.
- Fix the v1.2.4 rollback generation. It is `--to 29`, not 27. Verified: 29 = AMG 1.2.3 + magpie 0.1.4676, 30 = AMG 1.2.4 + magpie 0.1.4692, 31 = AMG 1.2.4 + magpie 0.1.4676.
- Record the live acceptance of the four 1.2.4 fixes on this deployment: single-file `grep`, the single-copy `skills_list` summary (53,344 bytes of text against 187,612 bytes of structured payload on the full catalogue), `recall` with `key` / `prefix`, and 40 tools listed with `annotations_mode=trusted`. The empty-`skills_root` wording was not exercised because this deployment sets the root; it stays covered by unit tests only.
- Version number is `1.2.5`.

See [v1.2.5 release notes](docs/releases/v1.2.5.md).

## 1.2.4

- `grep` accepts a single regular file path. A selected file is searched directly through the same `os.Root` boundary, regular-file check, binary-extension skip, `max_search_file_bytes` limit, ignore-case/context/files-only/max-results handling, and output budget as a directory walk, and emits the identical `path:line:content` line format. `glob` keeps directory-only semantics; a path that is neither a directory nor a regular file is rejected.
- `skills_list` no longer emits its payload twice. The tool now returns the compact summary as its text block and keeps the full `skills` array plus `content` in `structuredContent`, so a single call drops from about 152 KB of text to about 65 KB while the schema and structured contract stay unchanged. An empty catalog or an unmatched search returns a readable summary instead of an empty string.
- `recall` accepts the optional `key` and `prefix` filters its description already promised. An exact `key` wins over `prefix` when both are supplied, `prefix` matches by string prefix, and omitting both returns the whole note set. Filtered output stays indented JSON, no match returns `{}`, and per-scope isolation is unchanged.
- A deployment that leaves `skills_root` unset now reads as an optional integration rather than a fault: initialization and `get_agent_brief` say Skills are not configured here and do not ask the model to retry, a configured-but-unreadable root is still reported as a real failure, and `skills_list` / `skills_read` return `skills_root not configured`.
- Remove the single-host wording from the generated instructions, the task brief, and the docs: `the agent OS user` becomes the non-root account that runs the server, and the fixed Obsidian/AgentsView archive path becomes an optional deployment-configured archive with those products named only as an example. This repository's own project rules still arrive through the same `AGENTS.md` injection.
- Version number is `1.2.4`.

See [v1.2.4 release notes](docs/releases/v1.2.4.md).

## 1.2.3

- Bound the review baseline: `review_baseline_timeout_seconds` (default 10, 1–120) wraps the `git add -A` snapshot in a deadline, and a timeout, error, or `review_baseline_skip_paths` hit degrades the baseline to `HEAD^{tree}` instead of refusing the mutation. The `show_changes` workspace snapshot runs under the same deadline and fails with an actionable error, writing no review ref, when it expires. A written degraded `project-open` ref persists in the repository and keeps later calls on the cheap path; the 10-minute cooldown is keyed by repository, process-local, and only matters when that ref write failed. Each degradation is logged as an `amg_review_baseline` event, with an `error` field when there is one. The `run_command` baseline now honours its `workdir` argument.
- Slim the initialization instructions: the Skills index truncates each description to `skill_index_entry_bytes` (default 160, 80–400) and stops after `skill_index_max_bytes` of entry lines (default 24000, 1 KiB–1 MiB), then points at `skills_list` for full descriptions. `get_agent_brief` keeps the complete catalogue, and `discover` stays disabled.
- Skills catalogue cache hits now compare `SKILL.md` inode, size, mtime, and ctime only, so a hit opens no file. Any metadata change still falls back to the frontmatter fingerprint.
- `settings_get` and `settings_update` expose all 18 live settings, including the four new review/index keys and the `review_baseline_skip_paths` list.
- Rewrite the remaining input-schema descriptions that named other tools so each parameter describes itself.
- Send `Vary: Origin` on origin-denied 403 responses, including CORS preflight rejections.
- Omit the empty `jwks_uri` member from the OAuth authorization-server metadata document; every other field is unchanged.
- Both systemd unit files throttle at `MemoryHigh=400M`, hard-stop at `MemoryMax=800M`, and cap swap at `MemorySwapMax=512M`, so a runaway workspace command cannot exhaust the owner session as it did when a full-workspace review snapshot filled the old 400M cap.
- Version number is `1.2.3`.

See [v1.2.3 release notes](docs/releases/v1.2.3.md).

## 1.2.2

- Rewrite tool descriptions to state function only: drop behavior instructions, cross-tool references, and uppercase warning words. The 40 tool names and input schemas are unchanged.
- Add a top-level `title` to all 40 tools, so `tools/list` no longer emits tools without a title. In `default` mode every tool now declares all four safety hints explicitly; `settings_get`, `settings_update`, and `transfer_prepare` previously relied on implicit client defaults. `trusted` mode is unchanged: it still advertises the whole catalogue as read-only, non-destructive, and closed-world.
- Add browser CORS for the MCP entry points when `allowed_origins` is non-empty: whitelisted preflight answers 204 with the full `Access-Control-*` header set, unknown origins answer 403, actual responses expose `Mcp-Session-Id` and `WWW-Authenticate`, and `Access-Control-Allow-Credentials` is never sent. Empty `allowed_origins` keeps v1.2.1 behavior.
- Add `scripts/verify-gemini-web.sh`, a nine-check acceptance script for Gemini Web access that exits 1 on any failure and never prints the token.
- Document the Gemini Web compatibility table, the consent-page owner passkey, and CORS behavior.

See [v1.2.2 release notes](docs/releases/v1.2.2.md).

## 1.2.1

- Inline optional `bootstrap_files` in `get_agent_brief` and initialization instructions using `os.Root` regular-file reads within `work_root`. Cap the entire UTF-8-normalized bootstrap section at `max_output_bytes`.
- Cache empty and populated Skill catalogs using a single `SKILL.md` open per candidate and scan. Fingerprint the directory name, nanosecond mtime, file size, and bounded frontmatter snapshot so same-size edits with the same mtime still invalidate the cache.
- Expand `settings_get` and `settings_update` to 14 live settings, including `annotations_mode` (`"default"` or `"trusted"`) and `default_yield_ms` / `max_yield_ms`. Running Shell sessions use updated bounds on their next wait. Numeric `session_id` handles use the 46-bit range `[1<<40, 1<<46)` to fit in 13–14 decimal digits without scientific notation or rounding under `%.15g`.
- Point long-term memory guidance to the canonical on-disk archive. Read Obsidian `brain/` pages first, then `raw/transcripts/agentsview/` for exact wording. The former MemOS route is retired.

See [v1.2.1 release notes](docs/releases/v1.2.1.md).

## 1.2.0

- Replace fixed discovery/display counts with live Skill metadata, complete selected MCP tool summaries, caller-selected pages and existing text budgets.
- Add partial atomic hot updates for ten resource settings, defaults and ranges; keep authenticated workspace boundaries, transfer and patch safety.
- Resolve argv-only commands dynamically from PATH; unify Git execution/output handling, remove fixed plan/note counts and support parallel plan steps.

See [v1.2.0 release notes](docs/releases/v1.2.0.md).

## 1.1.7

- Fix `skills_list` to match a case-insensitive literal substring of either the Skill directory name or its catalog description. Discover capabilities such as `.xlsx` without knowing the Skill name. Preserve direct, bounded reads of the canonical directory, result ordering, and the existing tool contract; no new dependencies, index, or cache.

See [v1.1.7 release notes](docs/releases/v1.1.7.md).

## 1.1.6

### Chromium / Safari OAuth Callback Redirect Chain Compatibility

- Omit `form-action` from the `/oauth/authorize` `Content-Security-Policy` header while adding `base-uri 'none'` alongside `default-src 'none'; style-src 'unsafe-inline'; frame-ancestors 'none'`. Chromium (issue `#40923007`) and WebKit enforce `form-action` against every `302`/`303` redirect hop after an HTML `<form method="post">`, which otherwise blocks the server's `303 See Other` redirect chain to external OAuth callbacks (`https://oauth-redirect.googleusercontent.com` -> `https://gemini.google.com`).

See [v1.1.6 release notes](docs/releases/v1.1.6.md).

## 1.1.5

### Gemini OAuth Consent Form & Passkey Ergonomics

- Switch `/oauth/authorize` consent pages from `Referrer-Policy: no-referrer` to `Referrer-Policy: same-origin`. Under WHATWG Fetch §4.5, `no-referrer` causes browser HTML `<form method="post">` submissions to serialize `Origin: null`, producing `403 origin denied` when approving Gemini Web Connected Apps. `same-origin` preserves the exact tuple `Origin` on same-origin form POSTs while still omitting any `Referer` header on the `303 See Other` redirect to external OAuth callbacks.
- Accept `Origin: null` on `POST /oauth/authorize` only when the browser-enforced Fetch Metadata header `Sec-Fetch-Site` equals `same-origin`, and reject present-but-empty `Origin` headers, so privacy-shield browsers (Brave, Firefox strict `XOriginPolicy`) also complete authorization while cross-site or non-browser opaque `Origin: null` requests remain rejected with `403 origin denied` without consuming the one-time CSRF ticket.
- Accept both raw `<token>` and `Bearer <token>` (case-insensitive, evaluated in constant time for both forms) when validating the Owner passkey on `/oauth/authorize`.
- Ignore `use of closed file` (`poll.ErrFileClosing`) when clearing the stdin write deadline after a full `write_stdin` write whose child shell exited immediately upon consuming input.

See [v1.1.5 release notes](docs/releases/v1.1.5.md).

## 1.1.4

### Gemini Web Connected Apps & Remote OAuth Discovery

- Mount the authenticated stateful MCP handler at `/{$}` alongside `/mcp`, so Connected Apps origin-root probes (`HEAD /` and `POST /`) receive an RFC 9728 `401` `WWW-Authenticate` challenge rather than `404` and either `https://<host>` or `https://<host>/mcp` can be entered as the MCP URL.
- Serve `HTTP HEAD` (with matching headers and empty body) on all `/.well-known/oauth-protected-resource*`, `/.well-known/oauth-authorization-server*`, and `/.well-known/openid-configuration*` endpoints, and add `/.well-known/openid-configuration/mcp`.
- Support `https://*.domain/*` subdomain wildcards (and explicit `"https://*"` opt-in) in `DefaultOAuthRedirectPatterns()` and `oauth.allowed_redirect_uris`, covering all 6 Google Gemini Connected Apps callback environments (`*.googleusercontent.com`, `*.google.com`), `*.anthropic.com` / `claude.ai`, `*.openai.com` / `chatgpt.com`, and loopback out of the box while still rejecting arbitrary unapproved third-party callback domains by default.
- Default `oauth.access_token_ttl_seconds` to `2592000` (30 days, configurable up to 365 days) so Gemini Web sessions do not stall if the host skips background hourly token refresh.
- Emit structured zero-secret `amg_oauth` diagnostic events using server-owned route/method/status constants only.

### Filesystem Confinement & Out-of-the-Box Ergonomics

- Open `SKILL.md` and Skill support resources via `os.OpenRoot(skillBase)` with `O_RDONLY|syscall.O_NONBLOCK` and `IsRegular()` checks in `skills_models.go`, eliminating the `EvalSymlinks` -> `os.Open` TOCTOU window and blocking on non-regular entries such as FIFOs.
- Degrade individual absolute or dangling symlinks in `list_directory` to `symlink	-	<name>` via `os.Root.Lstat` instead of aborting the entire directory listing when `os.Root.Stat` enforces `RESOLVE_BENEATH` (for example on NixOS `~/.nix-profile`).
- Point newly connected agents in `initialize.instructions` directly to `agent-mcp-go-operations` and canonical `docs/configuration.md` for AMG server self-configuration.

See [v1.1.4 release notes](docs/releases/v1.1.4.md).

## 1.1.3

### Multi-agent operation

- Serialize task state per scope instead of globally. The notes and plans of one scope are written under a lock keyed by the resolved scope directory, so independent scopes run in parallel and one scope is never written twice at once. Review baselines serialize per repository and keep per-scope Git refs. A canceled caller releases its lock and never blocks another agent.
- `remember` keeps the existing top-level MCP tool surface: passing an empty `value` deletes that task-local note key of the current scope. This keeps the tool count identical to 1.1.2 and never touches shared long-term memory.
- Add an optional `workdir` argument to `run_command`. It is resolved against the configured `default_workdir` and must stay inside `work_root`; omitting it keeps the previous default. A missing path or a regular file is refused.
- Add a `default_workdir` configuration field. It selects the starting directory for relative paths and for tools that take no explicit directory, and must be an existing directory inside `work_root`.
- Remove task state of anonymous MCP sessions after 30 days without activity. Read-only `recall` and other existing-state reads refresh the session marker, so a read-heavy session keeps its TTL. Explicit scopes and ChatGPT conversation scopes are durable and are never removed by that sweep. Expired scopes are collected at startup and in a sweep that runs at most once an hour.

### Remote clients

- Add an `allowed_origins` configuration field for browser and desktop clients from another origin. Each entry is a bare origin with scheme and host, without path, query, fragment, or trailing slash, or `*` to accept every origin. Startup rejects malformed entries. The default stays unchanged: only the `public_url` origin is accepted.
- Keep Bearer authentication ahead of the Host and Origin checks, so a request without a valid token is still rejected as unauthorized regardless of its origin.

### OAuth clients

- Add an optional OAuth 2.1 authorization server for hosted MCP clients such as Google Gemini Web Connected Apps, Claude Web, and ChatGPT. It is off unless the new `oauth` configuration block is enabled, and it does not change the static owner Bearer token.
- Publish protected resource metadata (RFC 9728), authorization server metadata (RFC 8414), OIDC discovery, token, registration, and revocation endpoints. Gemini probes both the OAuth and OIDC metadata documents before it starts a flow.
- Support dynamic client registration (RFC 7591) for zero-credential setup, and pre-registered clients with a `client_id`, display name, redirect URIs, and an optional `client_secret_sha256` for the host's client-ID/client-secret fields.
- Issue authorization codes only after an owner-consent page accepts the Bearer token, and require PKCE `S256`, exact redirect matching, and CSRF-bound single-use consent tickets. Unknown or malformed `redirect_uri` values return 400 and never redirect.
- Refresh tokens do not rotate: a refresh returns a new access token with the same refresh token, and the OAuth identity stays stable per client so a stateful `Mcp-Session-Id` survives hourly refreshes without allowing cross-client session reuse.
- Accept OAuth access tokens on `/mcp` and `/mcp/stateless` through the official SDK's `auth.RequireBearerToken`. Unauthenticated requests now answer 401 with a `WWW-Authenticate` challenge that carries `resource_metadata` and `scope="mcp"`.
- Persist only SHA-256 digests of access tokens, refresh tokens, and client secrets, with mode `0600`. Dynamic clients, access tokens, and refresh tokens are capped, expired entries are swept on each request, and authorization codes and consent tickets are bounded in memory.
- Rate limit dynamic registration and passkey verification with `golang.org/x/time/rate`.

### Documentation

- Raise the bootstrap instructions budget from 24 KiB to 32 KiB and keep the Skills catalog preview at 13 KiB. The agent brief now names the default working directory.
- Document the multi-agent pattern: one explicit scope per agent, one `git worktree` per editing agent, and single-writer shared services.
- Document the OAuth configuration fields, the Gemini Web setup for both zero-credential and pre-registered clients, and the OAuth threat model.

See [v1.1.3 release notes](docs/releases/v1.1.3.md).

## 1.1.2

- Preserve existing task notes when reading their file fails; only a missing file starts an empty record. Reject JSON `null` instead of panicking on update.
- Check cancellation while scanning a text file, including lines skipped for a high offset.
- Make session input writes and output waits cancellable without replaying input or stopping the running session. A failed input write reports how many bytes were written; do not retry an entire partially written input.
- Distinguish shared-helper and upstream connection, call and close phases using the existing privacy-preserving diagnostics. Parallel fallback workers retain one parent scan stage.
- Keep module-first discovery, native MCP results, transfer contracts and ingress unchanged. These bounded fixes do not establish the root cause of earlier intermittent client timeouts.

## 1.1.1

- Add one in-flight slow warning after two seconds for active recognized RPCs, including the current server-owned stage and the existing request identifier. File open/read and command start/output-wait phases aid correlation without recording arguments or content.
- Keep HTTP/notification idle streams outside slow warnings, stop warnings at completion, and preserve cancellation, streaming and tool outcomes. No command retry or reconnect process is added.
- Exercise fresh-session initialize/list, task-scope continuity and lost-response writes with local official-SDK regression fixtures. Actual intermittent client timeouts remain unproven and require client-side correlation.
- Document bounded parallel read-only inspection and state inspection after a lost write response. Module-first navigation and owner boundaries remain unchanged.

## 1.1.0

### Module-first integration

- Initialization now directs agents to discover modules, list only a selected module, retrieve an exact schema on demand, and invoke a known tool without a listing preflight. `mcp_search_tools` accepts an empty query when `source` is provided.
- Module discovery and tool/schema listing reuse the canonical shared helper. Unknown tool counts are omitted instead of reported as zero; module purposes are not fabricated.
- AMG's global schema cache, background refresh, custom BM25 ranking, bilingual business dictionary and duplicate SDK catalog enumeration are removed. Unscoped search is an explicit bounded literal fallback with current-request failure reporting.
- Existing `shared_mcp_*` tools remain compatibility surfaces. Native tool invocation keeps the small official SDK adapter to preserve images, resources, structured results, `isError` and result metadata that a text helper envelope cannot carry directly.

### Compatibility and verification

- `force_refresh` remains accepted; listings are request-local and already fresh. The `score` field remains for wire compatibility, with no semantic-ranking claim. No retained index means no stale catalog rows are served.
- Workspace execution, transfer, attachments, review, task continuity and request diagnostics are unchanged. Client workflows still require user acceptance; ranking questionnaires do not establish it.

See [v1.1.0 release notes](docs/releases/v1.1.0.md).

## 1.0.3

### Improved

- Tool search preserves name, title, description and schema field boundaries. Per-field saturation limits repeated descriptive keywords; schema references remain available for recall without acting as strong execution intent.
- Authenticated MCP requests emit privacy-preserving request, review-stage, cancellation and completion diagnostics. Events contain server-owned labels and timing, with no commands, arguments, paths, credentials, results or raw errors. Commands are never retried automatically.

### Verification boundaries

- Ranking changes are regression-tested with fixed execution, capability-report and parameter-recall cases. These checks do not establish a new real-client Top3 percentage or resolve every reported network delay.
- File-transfer contracts and native attachment/review interfaces are unchanged. Client experience remains a separate manual acceptance surface.

See [v1.0.3 release notes](docs/releases/v1.0.3.md).

## 1.0.2

### Fixed

- Catalog enumeration now allows 30 seconds per route and a 45-second scan phase, keeping eight concurrent scans. The previous ten-second route cutoff could exclude a healthy service during initialization.
- Full paginated schemas are fetched through the official SDK into the existing in-process index. Exact lookup no longer accepts an abbreviated catalog entry without `inputSchema` or a different tool's schema.
- Stale catalog rows are labelled and excluded from exact-schema reuse. Partial failures retain safe per-source stage/category/duration diagnostics instead of only unavailable IDs.

### Limits and compatibility

- Catalog reads enforce per-source page, tool and metadata limits, HTTP/SSE size limits, cancellation, and cursor-cycle detection. No new persistent registry or shared-stack owner is introduced.
- Chinese lexical ranking, workspace and file-transfer interfaces, native attachment parameters, and review UI are unchanged. Real-client behavior and latency remain separate manual acceptance checks.

See [v1.0.2 release notes](docs/releases/v1.0.2.md).

## 1.0.1

### Fixed

- Permission-preservation tests now set the initial file mode explicitly, so restrictive `umask 077` does not turn a fixture assumption into a false runtime failure. CI uses that restrictive default.
- `import_host_file` retains its portable file-object/staged-file compatibility input without advertising that union as a host-native file field. The dedicated `import_chatgpt_file` file-object input remains the native attachment entry point.

### Improved

- Chinese and mixed-script tool search separates Han/Latin boundaries, avoids single-character noise, expands general business vocabulary, and lowers generic search-verb weights.
- Source-scoped search and exact schema lookup can reuse a fresh, successfully enumerated source from the existing in-process catalog.
- Global catalog scans have an overall budget and report incomplete results and unavailable sources explicitly, including work that could not start before the deadline.

### Client verification

- Server catalog and schema checks do not establish that a host has refreshed its inventory or granted attachment access. Real attachment import and review-card presentation still require client-specific verification.

See [v1.0.1 release notes](docs/releases/v1.0.1.md).

## 1.0.0

First public release of **AMG / Agent MCP Go**, a general-purpose remote agent workspace server over MCP.

### Added

- Official Go MCP SDK transport with authenticated stateful `/mcp` and stateless `/mcp/stateless` HTTP endpoints.
- Workspace file inspection, search, edits, structured patches, images, Shell process sessions, and Git operations.
- Streaming and chunked file transfer, no-clobber uploads by default, and MCP resource export.
- Change review resources, task plans and notes, scoped handover, and fresh initialization/discovery instructions.
- Optional on-demand consumption of existing local Skills and an external shared MCP CLI, including dynamic route search and native upstream MCP calls.
- Linux amd64 prebuilt archive and checksums, portable example configuration, and operator documentation.
- Explicit native Git status output for clean repositories, changes, and errors.
- Regular-file validation before text reads, rejecting FIFOs and devices without waiting for input.

### Support and limits

- Linux amd64 is the validated platform; source builds require Go 1.25+.
- Shell runs as the OS user without a sandbox. Task scopes are logical separation, not authorization.
- TTY programs are unsupported. Rollback is best effort and does not provide cross-process compare-and-swap.
- Host-native review cards and attachment behavior require client-specific verification.
- TLS ingress, shared services, and semantic memory are supplied separately by the operator.

See [v1.0.0 release notes](docs/releases/v1.0.0.md) for setup, verification commands, and known limitations.
