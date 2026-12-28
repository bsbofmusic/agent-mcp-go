<div align="center">
  <img src="assets/amg-hero.webp" alt="AMG · Agent MCP Go" width="820">
  <br><br>
  <p>
    <a href="https://github.com/bsbofmusic/agent-mcp-go/releases/latest"><img src="https://img.shields.io/github/v/release/bsbofmusic/agent-mcp-go?style=flat-square&color=00ADD8&label=release" alt="Latest Release"></a>
    <a href="https://github.com/bsbofmusic/agent-mcp-go/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/bsbofmusic/agent-mcp-go/ci.yml?branch=main&style=flat-square&label=CI" alt="CI Status"></a>
    <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/bsbofmusic/agent-mcp-go?style=flat-square&color=0F172A" alt="Go Version"></a>
    <img src="https://img.shields.io/badge/Linux-amd64%20%C2%B7%20arm64-1E293B?style=flat-square" alt="Linux amd64 and arm64">
    <a href="LICENSE"><img src="https://img.shields.io/badge/License-MITNC--1.0-red.svg?style=flat-square" alt="MIT + NO CLAUDE License (MITNC-1.0)"></a>
  </p>
  <p>
    <strong>English</strong> · <a href="README.zh-CN.md">简体中文</a>
  </p>
  <p>
    <a href="#quick-start">Quick Start</a> ·
    <a href="#benchmarks">Benchmarks</a> ·
    <a href="#how-amg-compares">Comparison</a> ·
    <a href="#10-tools-at-a-glance">10 Tools</a> ·
    <a href="#optional-integrations">Integrations</a> ·
    <a href="#upstream-retirement-roadmap">Roadmap</a> ·
    <a href="docs/security.md">Security</a>
  </p>
  <p>
    <strong>Give any AI agent a hardened host workspace over standard MCP.</strong><br>
    One static Go binary (~19 MB, <code>CGO_ENABLED=0</code>) for files, interactive Shell, native Git, 300 MiB+ chunked transfers, OAuth 2.1, and on-demand Skills/MCP orchestration.
  </p>
</div>

> [!IMPORTANT]
> **Building with Grok.** Grok Bot drives AMG in production as a remote MCP server over Streamable HTTP: it connects to the public HTTPS endpoint `<public_url>/mcp` (or `/mcp/stateless`) and authenticates with the static `Authorization: Bearer <mcp-token>` header on its custom connector. Grok Build can attach the same remote endpoint with a static header, or launch AMG locally over stdio. See [Connect Grok Bot and Grok Build](#connect-grok-bot-and-grok-build).

## Quick Start

> [!TIP]
> Requires AMG **v4.2.0+** for `init` and `--stdio`. Install `ripgrep` for `search`/`find` tree & glob and `git` for Git commands. AMG starts cleanly without either and logs one startup warning if `rg` is missing.

### 1. Install on Linux (amd64 or arm64)

```sh
set -eu
case "$(uname -m)" in
  x86_64) arch=amd64 ;;
  aarch64) arch=arm64 ;;
  *) echo 'Unsupported CPU architecture' >&2; exit 1 ;;
esac
tag=$(curl -fsSLI -o /dev/null -w '%{url_effective}' https://github.com/bsbofmusic/agent-mcp-go/releases/latest)
tag=${tag##*/}
mkdir "amg-$tag" && cd "amg-$tag"
release="https://github.com/bsbofmusic/agent-mcp-go/releases/download/$tag"
archive="agent-mcp-go-$tag-linux-$arch.tar.gz"
curl -fLO "$release/$archive"
curl -fLO "$release/checksums.txt"
awk -v name="$archive" '$2 == name' checksums.txt | sha256sum -c -
tar -xzf "$archive"
install -Dm755 agent-mcp-go "$HOME/.local/bin/agent-mcp-go"
```

### 2. Run over HTTP or Local Stdio

**HTTP (remote & multi-agent, all 10 tools + OAuth 2.1):**

```sh
agent-mcp-go init --work-root "/path/to/workspace"   # creates private config + 48-char token (0600)
agent-mcp-go                                         # starts on 127.0.0.1:3100
curl -fsSI http://127.0.0.1:3100/healthz             # shows X-AMG-Version
```

**Local stdio (zero config, concurrent clients supported):**

```json
{
  "command": "agent-mcp-go",
  "args": ["--stdio", "--work-root", "/path/to/workspace"]
}
```

<details>
<summary><strong>Connect clients (Bearer header, Grok Bot, Grok Build, Gemini Web, Claude Web, DSH, Codex, Cursor)</strong></summary>

- **Static Bearer header (CLI / desktop / local):** URL `http://127.0.0.1:3100/mcp` (or `/mcp/stateless`) with `Authorization: Bearer <contents of mcp-token>`.
- **Hosted Web clients (OAuth 2.1 with PKCE + zero-credential DCR):** Expose behind HTTPS on a dedicated subdomain (never a subpath), set `public_url`, `allowed_origins`, and `"oauth": { "enabled": true }`, then connect to `<public_url>/mcp/stateless` leaving Client ID/Secret blank and approve consent with your `mcp-token`.
- **Gemini Web battle-tested notes:** Prefer `/mcp/stateless` to prevent session drift; set `"annotations_mode": "trusted"` on private single-owner hosts; disable reverse-proxy response buffering and set read timeout to 600-900s. **2,048-character `initialize` ceiling:** Gemini Web truncates MCP `initialize.instructions` at exactly 2,048 characters; AMG omits hardcoded prose boilerplate and orders handshake instructions `Bootstrap context` (`bootstrap_files`, e.g. `AGENTS.md`) → `Environment` → `Project instructions` (when present) → `Available Skills` so concise operator rules and host environment fit cleanly inside Gemini Web's first-turn window (keep `initialize_max_bytes` at its default 64 KiB since it counts UTF-8 bytes rather than characters, and use `brief` or `skills(action=list)` on demand for the full catalogue). **For direct binary / 300 MiB `file_transfer` uploads & downloads**, open Gemini **Task Settings** and turn on **"Allow remote computer to access the network"** so the sandbox can call AMG's HTTP transfer URLs directly (otherwise it cannot reach your host).
- **ChatGPT Web (discontinued):** Active maintenance and client-specific compatibility work for ChatGPT Web have been discontinued. Standard MCP clients (Grok Bot, Grok Build, Gemini Web, Claude, Codex, Cursor, DSH, and other OAuth 2.1 / Bearer / stdio hosts) remain actively supported.
- Full per-client recipes live in [docs/integrations.md](docs/integrations.md#first-http-connection).

</details>

### Connect Grok Bot and Grok Build

- **Grok Bot (remote Streamable HTTP, static Bearer header):** Grok Bot reaches remote MCP servers from its own backend, so expose AMG on a public HTTPS origin as described in [docs/integrations.md](docs/integrations.md#http-clients-and-ingress). Add AMG as a custom connector of type **Remote HTTPS**, set the server URL to `<public_url>/mcp` (or `<public_url>/mcp/stateless`), and add the HTTP header `Authorization: Bearer <contents of mcp-token>`. Keep the token in that header field, not in a chat message. Then call `brief` with `{"sections":"time"}` to verify the connection.
- **Grok Build (remote HTTP or local stdio):** For the remote endpoint, run `grok mcp add --transport http amg <public_url>/mcp --header "Authorization: Bearer ${AMG_TOKEN}"` with `AMG_TOKEN` set to the trimmed contents of `token_file`, or declare the same server in `~/.grok/config.toml`. For a local workspace, use `grok mcp add amg -- agent-mcp-go --stdio --work-root /path/to/workspace`. Check either entry with `grok mcp list` or `grok mcp doctor amg`.
- **OAuth 2.1 note:** Grok Bot and Grok Build both support OAuth 2.1 with PKCE, and AMG includes an optional OAuth 2.1 authorization server. AMG accepts a dynamic client registration only when every redirect URI is a clean HTTPS URL or an HTTP loopback URL that matches `oauth.allowed_redirect_uris`. The built-in defaults cover Google, Claude, ChatGPT, and loopback callbacks, but not `https://grok.com/*`, and they reject non-HTTPS custom schemes. The static Bearer header does not depend on that allowlist, which is why the recipes above use it.

## Highlights

- **Upstream-Standard Core:** Built directly on the official [`modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk) (Streamable HTTP, `IOTransport` for stdio, OAuth 2.1 discovery) and Go stdlib `os.OpenRoot` confinement. AMG defines its own HTTP `PATCH` framing for resumable uploads. Docker is optional.
- **One Workspace, Any Client:** Connect Grok Bot, Grok Build, Gemini Web, Claude, Codex, Cursor, DSH, or any standard MCP client to the same workspace with bounded on-demand context (`AGENTS.md` / `CLAUDE.md`, Skills index, live upstream MCP discovery).
- **Production Hardened:** Concurrent multi-agent `git worktree` support, independent Shell yield windows, process-tree termination with zero orphans, 16 MiB chunked uploads with SHA-256 & `409` no-clobber, and hot-tunable limits via `settings`.

## Benchmarks

These historical results were [first published](https://github.com/bsbofmusic/agent-mcp-go/commit/acad54fd647fec24af7a8e17e081ef5924c33b01) on the **v4.2.0** codebase. The 16 adversarial and concurrency tests ran on a single Linux `amd64` host with a `CGO_ENABLED=0` release binary. The search benchmark requires `ripgrep` (`rg`) on `PATH`.

| Metric | Measured Result | Notes |
| --- | --- | --- |
| Static binary size | **~19 MB** | Excludes external tools such as `rg` |
| 16-worker concurrency storm (320 mixed calls) | **0.19s total · P50 7.8 ms · P99 20.7 ms** | 320/320 succeeded over `/mcp/stateless` |
| Resident memory & FDs after full stress suite | **13.8 MB → 21.0 MB RSS · 8 → 8 FDs** | Zero descriptor or goroutine leak |
| 6.4 MB `ripgrep` match flood | **45.1 ms** (bounded to 1 MiB cap) | Prevents context blowup & OOM |
| 10 MB Shell stdout flood & process-tree stop | **58.6 ms** · **0 orphan processes** | Linux process-group termination |
| Malicious FIFO (`mkfifo`) read guard | **0.6 ms** clean rejection | Non-blocking open prevents server hang |
| 32 MiB chunked `PATCH` upload (16 MiB chunks) | **100% SHA-256 match** | `409` no-clobber + SSRF import guard |

## How AMG Compares

| Capability | **AMG** | SSH / Shell Wrappers | Docker / K8s MCP Stacks | Raw Local Stdio Scripts |
| --- | :---: | :---: | :---: | :---: |
| Single static Linux binary | Yes | Partial | No | No (Node / Python runtime) |
| Kernel-enforced `os.OpenRoot` file confinement | Yes | No | Container-only | Usually ad-hoc path checks |
| Hosted Web OAuth 2.1 (PKCE + DCR, zero-config) | Yes | No | External IdP required | No |
| 300 MiB+ resumable chunked transfer + SHA-256 | Yes | No | Rare | No |
| On-demand Skills & progressive upstream MCP | Yes | No | Enterprise / heavy | No |
| Concurrent multi-agent Shell yield & tree kill | Yes | Fragile | Heavy | Single-client only |

> [!NOTE]
> **Non-Goals:** AMG intentionally does **not** manage arbitrary upstream `stdio` subprocesses, import third-party client configs, hardcode private memory database parsers (SQLite/IWE/Obsidian/Mem0 connect over standard MCP or on-disk archives), or bundle Docker / a pure-Go `ripgrep` reimplementation.

## Architecture

<div align="center">
  <img src="assets/amg-open-architecture.svg" alt="AMG Architecture" width="900">
</div>

## 10 Tools at a Glance

The HTTP surface registers 10 direct tools with zero legacy aliases or projection layers (local `--stdio` registers the 6 local workspace tools: `shell`, `read_file`, `edit_file`, `find`, `search`, `brief`).

| Tool | Actions / Modes | Highlights |
| --- | --- | --- |
| `shell` | `exec`, `stdin`, `stop`, `argv` | Resumable commands; keeps log head and tail on overflow (32 KiB default) |
| `read_file` | text, image | Numbered text (64 KiB default), long-line continuation and native MCP images |
| `edit_file` | `write`, `replace`, `batch` | Atomic single-file write or up to 64 unique, non-overlapping replacements inside `os.OpenRoot` |
| `find` | `list`, `tree`, `glob` | `os.OpenRoot` confinement; `tree`/`glob` run on `ripgrep` (gitignore-aware) |
| `search` | grep | `ripgrep` with context; defaults to 50 results (`max_results: 0` removes count cap); `grouped: true` prints paths once |
| `skills` | `list`, `read` | Ordered multi-root `skills_roots` cache, `os.OpenRoot`-confined support reads, `limit`/`compact` |
| `mcp` | `sources`, `tools`, `schema`, `call` | Live upstream discovery via `mcp_servers` or AgentGateway Admin API, per-source fault isolation |
| `brief` | `identity`, `skills`, `project`, `bootstrap`, `config`, `time` | Single read-only status entry; reads `AGENTS.md` with automatic same-dir `CLAUDE.md` fallback |
| `file_transfer` | `prepare`, `export`, `import` | Capability-URL HTTP transfers up to `max_file_bytes` (300 MiB default), 16 MiB `PATCH` chunks, SHA-256, `409` no-clobber, SSRF guard |
| `settings` | hot tuning & `reset` | Live runtime limit tuning without restart; preserves `mcp_servers` on `reset` |

## Optional Integrations

AMG runs completely standalone. Add shared Skills, external MCP servers, or persistent memory via open contracts:

| Capability | Open Contract | Recommended Example |
| --- | --- | --- |
| **Skills** | [`skills_roots`](docs/integrations.md#local-skills) (or legacy `skills_root`) | Any directory tree of `SKILL.md` packages |
| **External MCP** | [`mcp_servers`](docs/integrations.md#explicit-upstream-mcp-servers) or [`agentgateway_admin_url`](docs/integrations.md#agentgateway-native-admin-api-contract) | Direct Streamable HTTP servers or [AgentGateway](https://github.com/agentgateway/agentgateway) |
| **Persistent Memory** | [On-disk archive](docs/integrations.md#task-continuity-and-memory) inside `work_root` | [IWE](https://github.com/iwe-org/iwe) (Markdown knowledge graph) · [Obsidian](https://obsidian.md/) |

## Platform Support

The AMG server supports only Linux `amd64` and `arm64`. [CI](.github/workflows/ci.yml) runs the full regression suite natively on both architectures. For persistent operation, see the [example systemd user service](docs/configuration.md#optional-user-service).

AMG uses `os.OpenRoot` for workspace access and `/proc/self/fd` to bind `rg` to open files and directories. It manages shell commands with POSIX process groups, uses `flock` for locking, and opens FIFOs with `O_NONBLOCK` to avoid blocking.

## AI-Native Bundled Skill

Human engineers read this README; AI agents can load the bundled deployment-neutral Skill at [`skills/agent-mcp-go/SKILL.md`](skills/agent-mcp-go/SKILL.md) (with deeper parameter recipes in [`references/tool-recipes.md`](skills/agent-mcp-go/references/tool-recipes.md)):

```sh
cp -r skills/agent-mcp-go ~/.skills-manager/skills/   # or any directory your agent scans
```

## Upstream Retirement Roadmap

AMG prefers upstream standards over local code. Each adapter below will be retired once its upstream replacement meets the acceptance condition:

| # | Current Adapter | Retirement Condition & Upstream Tracking |
| --- | --- | --- |
| 1 | AgentGateway dump & `# agw-desc` parsing | Stable runtime API returning active route IDs, paths, and descriptions without initializing backends. [AgentGateway #4724](https://github.com/agentgateway/agentgateway/issues/4724) · [PR #4808](https://github.com/agentgateway/agentgateway/pull/4808) |
| 2 | `initialize` Skills index & local `skills` tool | [Skills protocol support](https://github.com/modelcontextprotocol/go-sdk/pull/1238) (SEP-2640) merged into Go SDK `main`. The [v1.9.1 release](https://github.com/modelcontextprotocol/go-sdk/tree/v1.9.1) does not include it. Retire the local tool once a stable release and target clients such as Gemini and Claude support it end to end. [ext-skills](https://github.com/modelcontextprotocol/ext-skills) · [Filesystem provider PR #1240](https://github.com/modelcontextprotocol/go-sdk/pull/1240) |
| 3 | Progressive upstream MCP discovery | Stable open-source gateway or SDK offers on-demand list/schema/call, native passthrough, and per-route fault isolation (closed-source Enterprise modes excluded). [AgentGateway #1239](https://github.com/agentgateway/agentgateway/issues/1239) · [Tool modes](https://docs.solo.io/agentgateway/standalone/latest/mcp/tool-mode/) |
| 4 | Built-in OAuth 2.1 issuer & DCR | Open-source gateway + lightweight IdP handles target clients with CIMD & `iss` validation (RFC 7591 DCR is deprecated in `2026-07-28`); owner bearer checks stay in AMG. [2026-07-28 Changelog](https://modelcontextprotocol.io/specification/2026-07-28/changelog) · [SEP-2468](https://modelcontextprotocol.io/seps/2468-recommend-issuer-claim-for-auth) · [AgentGateway #4807](https://github.com/agentgateway/agentgateway/issues/4807) |
| 5 | Non-interactive Shell task polling | Stable `io.modelcontextprotocol/tasks` ([SEP-2663](https://modelcontextprotocol.io/seps/2663-tasks-extension), replacing legacy SEP-1686) in Go SDK & target clients covers polling, cancellation, and recovery; interactive `stdin` and process trees stay in AMG. [Go SDK #1559](https://github.com/modelcontextprotocol/go-sdk/issues/1559) · [Go SDK #1335](https://github.com/modelcontextprotocol/go-sdk/issues/1335) |
| 6 | Resumable 16 MiB `PATCH` framing | Standard protocol (e.g., [tus](https://tus.io/protocols/resumable-upload)) fits agent sandboxes while preserving staging, limits, whole-file SHA-256, and `409` no-clobber commits. |

### Future Native Adoption Radar (MCP `2026-07-28`+)

Prioritized upgrade checklist for keeping AMG a single-binary, zero-bloat core while adopting official MCP capabilities:

| Priority | Capabilities & Standards | Why & When to Adopt |
| --- | --- | --- |
| **1 · Adopt Next** *(pure upstream, zero new tools)* | **Stateless core** (SEP-2575 / SEP-2567 + `server/discover`), **list cache hints** (SEP-2549 `ttlMs` / `cacheScope`), **HTTP routing headers** (SEP-2243 `Mcp-Method` / `Mcp-Name`) & **W3C Trace Context** (SEP-414), **OAuth CIMD + `iss`** ([SEP-2468](https://modelcontextprotocol.io/seps/2468-recommend-issuer-claim-for-auth)), inline **`notifications/progress`** ([Progress spec](https://modelcontextprotocol.io/specification/2026-07-28/basic/patterns/progress)) | Already supported in [`go-sdk v1.7.0+`](https://github.com/modelcontextprotocol/go-sdk) and [MCP `2026-07-28`](https://modelcontextprotocol.io/specification/2026-07-28/changelog). Unifies stateless transport, cuts repeated schema traffic, improves proxy observability, and emits progress whenever a client passes `progressToken`. |
| **2 · Replace Local Code** *(official extensions)* | **Skills** (`io.modelcontextprotocol/skills`, [SEP-2640](https://github.com/modelcontextprotocol/ext-skills)), **Tasks** (`io.modelcontextprotocol/tasks`, [SEP-2663](https://modelcontextprotocol.io/seps/2663-tasks-extension)), **Stateless Multi-Round-Trip `input_required`** (SEP-2322) | `go-sdk/extensions/skills` is on `main` and absent from AMG's pinned SDK v1.9.1. Track Tasks in [Go SDK #1559](https://github.com/modelcontextprotocol/go-sdk/issues/1559). Adopt once Go SDK & target clients stabilize to delete AMG's local adapters and support standard confirmation flows. |
| **3 · Watchlist** | **Events extension** ([SEP-3415](https://modelcontextprotocol.io/seps/3415-events-extension)) | Finalized Nov 2026 for async build, test and file-change subscriptions. Adoption awaits Go SDK and host support. |
| **4 · Explicitly Skipped** | Deprecated **Roots / Sampling / Logging** (SEP-2577); UI-centric **MCP Apps** (SEP-1865); **custom batch file DSLs**; **mandatory AgentGateway dependency** | Keep AMG lean: clients already parallelize `tools/call` (or use `shell` for bulk edits), and AgentGateway remains an optional outer multi-server gateway rather than a required runtime base. |

**Long-term core:** Authenticated host workspace execution (`os.OpenRoot` confinement, bounded `ripgrep`, POSIX process groups, safe staging & commits, and hot-tunable settings).

<details>
<summary><strong>Public Go Modules &amp; Native Platform Capabilities (go.mod is the version truth)</strong></summary>

| Capability | Source | Responsibility |
| --- | --- | --- |
| MCP protocol & transports | [`modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk) | Server, `IOTransport` for stdio, Streamable HTTP, `auth.RequireBearerToken`, OAuth metadata |
| Tool JSON Schema | [`google/jsonschema-go`](https://github.com/google/jsonschema-go) | Deriving and validating tool schemas from Go structs |
| YAML frontmatter | [`go.yaml.in/yaml/v3`](https://github.com/yaml/go-yaml) | Parsing `SKILL.md` frontmatter |
| Rate limiting | `golang.org/x/time/rate` | Token bucket rate limits for OAuth |
| Native host capabilities | Go `os.Root`, `os/exec`, `log/slog`, native `git` & `ripgrep` | Sandboxing, process execution, structured logging, Git, and file search |

</details>

## Build from Source

Build on Linux with **Go 1.26+**. The full test suite needs `git` and `rg` (ripgrep) on `PATH`.

```sh
CGO_ENABLED=0 go test -count=1 ./...  # Linux full suite
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go build -buildvcs=false -trimpath -o agent-mcp-go .
```

## Documentation & License

- [Configuration reference](docs/configuration.md) · [Client & ecosystem integrations](docs/integrations.md) · [Security model](docs/security.md) · [Security Policy](SECURITY.md) · [Contributing](CONTRIBUTING.md) · [Changelog](CHANGELOG.md)
- [AMG v4.4.0](https://github.com/bsbofmusic/agent-mcp-go/blob/v4.4.0/LICENSE) was released under MIT. AMG v4.4.1 uses the [MIT + NO CLAUDE License (MITNC-1.0)](LICENSE) (`SPDX-License-Identifier: LicenseRef-MITNC-1.0`). Patch grammar and workspace tool semantics draw inspiration from [Codex Free](https://github.com/hypnguyen1209/codex-free) (MIT). See [NOTICE](NOTICE).
