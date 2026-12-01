# AMG · Agent MCP Go

**English** | [简体中文](README.zh-CN.md)

**Give any AI agent a full-powered Linux workspace over standard MCP.** One static Go binary turns your host into an authenticated remote execution environment with files, Shell, Git, chunked transfers, and dynamic Skill/MCP orchestration.

**Upstream-Standard · Unified Orchestration · Full-Powered Execution**

![AMG architecture: compatible MCP agents connect to the standalone core, with open extension contracts for Skills, external MCP routes, and workspace memory](assets/amg-open-architecture.svg)

[Quick start](#quick-start) · [Core pillars](#why-amg) · [12 tools](#full-powered-workspace-capabilities) · [Integrations](#optional-integrations) · [Configuration](docs/configuration.md) · [Security](docs/security.md) · [Release Notes](https://github.com/bsbofmusic/agent-mcp-go/releases/latest)

## Why AMG

Most remote agent setups either wrap fragile shell scripts in custom protocols or force you to deploy a heavy multi-service stack just to edit a file. AMG takes the opposite approach:

1. **Upstream-Standard, Zero Reinvented Wheels**
   - Built directly on the official Go MCP SDK (`github.com/modelcontextprotocol/go-sdk`), standard Streamable HTTP (`/mcp` stateful and `/mcp/stateless`), and standard OAuth 2.1 + PKCE (`S256`) + RFC 7591 Dynamic Client Registration + RFC 9728/8414 discovery.
   - Compiles into a single `CGO_ENABLED=0` static binary with only four direct Go dependencies (`go-sdk`, `jsonschema-go`, `yaml.v3`, `x/time/rate`), executing real POSIX shells (`os/exec`) and the native `git` and `rg` (ripgrep) binaries.
   - Exposes open file and CLI contracts (`skills_root`, `shared_mcp_bin`, on-disk archive) instead of proprietary glue. Run it standalone or plug in your own tools with zero daemon sprawl.

2. **Unified Orchestration Across Agents and Ecosystems**
   - **One workspace, any client:** Connect ChatGPT, Gemini Web, Claude, Doubao Work, Qoder, or any MCP-compatible web, desktop, or CLI agent to the same Linux environment without vendor lock-in.
   - **Single source of truth, zero duplicate registries:** AMG never mirrors external catalogs or runs stale background indexers. At `initialize`, it sends a bounded, compact Skills index (`skill_index_entry_bytes` / `skill_index_max_bytes`) alongside workspace `AGENTS.md` and optional `bootstrap_files`, then loads full Skill bodies through `skills` and live external MCP schemas through `mcp` strictly on demand. Changes to Skills or upstream MCP routes take effect on the very next call with zero restarts.
   - **Multi-agent concurrency with scope isolation:** Multiple agents can hit one server simultaneously. Per-scope locking isolates task plans, notes, and handover checkpoints (`scope`); per-repository locking and per-scope Git refs isolate change reviews; `git worktree` support keeps parallel code edits collision-free.

3. **Full-Powered Execution, Hardened for Production**
   - **12 workspace tools, registered directly:** `shell`, `read_file`, `edit_file`, `find`, `search`, `show_changes`, `skills`, `mcp`, `brief`, `task_state`, `file_transfer` and `settings`. Each one takes a single `action`/`mode` discriminator plus flat parameters, so a model picks a verb instead of guessing between overlapping names. Resumable Shell sessions with 46-bit float-safe handles, atomic patching with rollback and `dry_run`, chunked transfers up to 300 MiB (16 MiB PATCH chunks, server-side SHA-256, no-clobber default), and the MCP Review UI all live behind those 12 names.
   - **Zero-friction hosted client sign-in:** Built-in OAuth 2.1 server whose access and refresh tokens never expire server-side by default (both TTLs default to `0`; a positive TTL remains available as an optional limit), non-rotating refresh tokens, a one-year `expires_in` compatibility hint so no client invents a short lifetime of its own, CORS preflight support, and configurable `annotations_mode` (`default` semantic hints vs. `trusted` low-friction mode for private single-owner hosts) so browser clients like Gemini Web connect with empty Client ID/Secret and run smoothly.
   - **Fast and bounded under heavy load:** `os.OpenRoot` confinement blocks symlink escapes; `(inode, size, mtime, ctime)` stat fast-paths serve cached Skills metadata with zero file opens; bounded review baselines (`review_baseline_timeout_seconds` and `review_baseline_skip_paths`) degrade cleanly to `HEAD^{tree}` on multi-gigabyte repositories instead of stalling; concurrent shell calls no longer queue behind each other's yield windows; runtime settings hot-update through `settings` without a restart. The surface is exactly these 12 directly registered tools — there is no second, legacy surface to switch between and no runtime tool-surface switch; rolling back means running the previous binary or Nix generation.

## Public modules and native capabilities

AMG is built on public wheels, not on reimplementations. Every row below is either a public Go module AMG links against or a native capability it calls directly; nothing in this table is a bespoke protocol, framing layer, or replacement scheduler.

| Capability | Public source | What AMG uses it for |
| --- | --- | --- |
| MCP protocol, transports, auth middleware | [`modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk) | Server, Streamable HTTP (`/mcp` stateful, `/mcp/stateless`), `auth.RequireBearerToken`, `oauthex` discovery and resource-metadata types. AMG adds handlers and policy, never a second protocol implementation. |
| JSON Schema for tool contracts | [`google/jsonschema-go`](https://github.com/google/jsonschema-go) | Deriving each tool's input and output schema from its Go struct, and validating the advertised contract in tests. |
| YAML parsing | [`yaml/go-yaml`](https://github.com/yaml/go-yaml) (`go.yaml.in/yaml/v3`), the YAML organization's maintained, drop-in continuation of the archived `go-yaml/yaml` | Reading `SKILL.md` frontmatter for the canonical Skills index. |
| Token-bucket rate limiting | [`golang.org/x/time/rate`](https://pkg.go.dev/golang.org/x/time/rate) | Bounding OAuth registration, consent-ticket, and passkey attempts. |

**Native platform capabilities.** AMG deliberately consumes the platform instead of wrapping it:

| Capability | Provided by | Used for |
| --- | --- | --- |
| `os.Root` confinement | Go standard library (`os`) | Filesystem sandboxing for `find`, `read_file`, `edit_file`, and workspace writes; symlink escapes are refused by the runtime, not by a hand-rolled path checker. |
| Process execution | Go standard library (`os/exec`) | Spawning POSIX shells and argv binaries, process groups, and Ctrl-C delivery. |
| Git | the host's native `git` | Change review baselines, per-scope `refs/amg/review/*`, and worktree workflows — invoked as the real binary, never reimplemented. |
| File search and traversal | [`ripgrep`](https://github.com/BurntSushi/ripgrep) (`rg`), a required host binary | `search`, `find(mode=glob)` and `find(mode=tree)`: ripgrep's own parallel traversal, regex engine, `.gitignore` handling, glob matching and binary-file detection. AMG adds the `os.OpenRoot` containment check before each run (never `--follow`) and the output bounds. There is no fallback engine: the service refuses to start without `rg`. |
| Structured logging | Go standard library (`log/slog`) | One JSON object per line on stderr (collected by journald), including the MCP SDK's own logger at WARN and above. |

**Dynamic public consumption.** Two integrations are discovered at runtime, not vendored: the **Skills Manager** library through the `skills_root` directory contract, and **AgentGateway**-owned MCP routes through the `shared_mcp_bin` stdio adapter contract. AMG holds no copy of either catalogue and no index of them.

**Version truth is `go.mod`, and only `go.mod`.** This README lists modules and responsibilities on purpose and carries no version numbers, so the documentation cannot drift from the dependency graph. Before every release the maintainer runs `go list -m -u` and moves each direct module to its latest stable version, recording the frozen snapshot in the changelog and release notes; see the [latest release notes](https://github.com/bsbofmusic/agent-mcp-go/releases/latest) for the current one. When a public module covers a capability adequately, AMG takes the upgrade instead of growing a local fork.

## Full-powered workspace capabilities

AMG advertises 12 tools, each registered directly with its own handler. There is no projection layer and no second surface to switch between. The running server reports its own version in the first line of `brief(sections=config)` and in the `X-AMG-Version` header of `/healthz`; `tools/list` is the live surface:

| Tool | Covers | Highlights |
| --- | --- | --- |
| `shell` | exec, stdin, stop, argv | POSIX shell execution, configurable yield windows, resumable background sessions, Ctrl-C / process-group termination, direct argv binary execution |
| `read_file` | text, image | Line-bounded numbered reads and native MCP image blocks, chosen by extension; binary content under a text name is refused with an error |
| `edit_file` | write, patch | Atomic whole-file write, surgical multi-file patch with rollback, `dry_run` preflight |
| `find` | list, tree, glob | `os.OpenRoot` confinement; tree and glob run on ripgrep (gitignore-aware, generated/vendor directories skipped), list shows the raw single-level directory |
| `search` | grep | ripgrep-backed regex (Rust syntax) search with include glob, case folding, context lines, binary-file skipping and bounded results |
| `show_changes` | review | Per-repo baseline serialization, per-scope `refs/amg/review/*` tracking, bounded snapshot deadlines, MCP Review UI resource |
| `skills` | list, read | Stat-cached Skills discovery, on-demand support file reads, `limit`/`compact` |
| `mcp` | sources, tools, schema, call | Live upstream MCP module discovery and native result passthrough; no second registry |
| `brief` | brief, env, project, saved, config, notes, time | One read-only status entry, sectioned so the full catalogue is paid only on request |
| `task_state` | plan, notes | Per-scope serialized task scratch; 30-day automatic cleanup for anonymous sessions |
| `file_transfer` | prepare, export, import | Capability-URL HTTP upload/download up to `max_file_bytes` (300 MiB default), 16 MiB PATCH chunks, server-side SHA-256, no-clobber default (`409` unless `overwrite=true`); `import` fetches a file object's public HTTPS URL (private, loopback, link-local and reserved addresses refused) or a `staged:<name>` file |
| `settings` | hot tuning | Every tunable limit with `reset`, read back through `brief(sections=config)` |

These 12 tools are registered directly, each with its own handler — there is no projection layer and no legacy alias surface. Older tool names such as `exec_command`, `apply_patch`, or `get_agent_brief` are gone; their capabilities live inside the tools above. Rolling back a release means deploying the previous binary or Nix generation, not flipping a runtime switch.

## Bundled agent Skill

The repository ships a deployment-neutral Agent Skill at [`skills/agent-mcp-go/SKILL.md`](skills/agent-mcp-go/SKILL.md). It teaches a model to discover the live catalogue first, then use the merged action/mode tools, the dynamic parameters (`brief` sections, `skills` paging, `edit_file dry_run`, `settings` hot tuning), stateless `scope` handoff and chunked transfer. It hardcodes no tool count and no host detail, so it works against any AMG deployment:

```sh
cp -r skills/agent-mcp-go ~/.skills-manager/skills/   # or any directory your client scans
```

Deeper parameter recipes live in [`skills/agent-mcp-go/references/tool-recipes.md`](skills/agent-mcp-go/references/tool-recipes.md).

## Optional integrations

AMG runs completely standalone. When you want shared Skills, external MCP servers, or cross-session memory, connect any provider that satisfies these open contracts:

| Capability | Open integration contract | Recommended example |
| --- | --- | --- |
| **Skills** | [`skills_root`](docs/integrations.md#local-skills): local directory of `SKILL.md` packages | Skills Manager |
| **External MCP tools** | [`shared_mcp_bin`](docs/integrations.md#shared-mcp-cli-contract): stdio route adapter executable | [AgentGateway](https://github.com/agentgateway/agentgateway) + compatible adapter |
| **Persistent memory** | [On-disk archive](docs/integrations.md#task-continuity-and-memory): Markdown and transcript archive inside `work_root` | [Obsidian](https://obsidian.md/) + [AgentsView](https://github.com/kenn-io/agentsview) |

AMG does not install, bundle, or manage these providers. Leaving `skills_root` empty or `shared_mcp_bin` unset keeps the core workspace server completely self-contained.

## Quick start

**Requirements:** Linux amd64, `curl`, GNU `sha256sum`, `tar`, and Python 3 (plus POSIX shell and `git` on the host). Run AMG under a dedicated non-root OS account; a valid token grants command execution as that user (see [Security](docs/security.md)).

### 1. Download and verify

```sh
# Resolve the newest published release; GitHub redirects /releases/latest to its tag.
tag=$(curl -fsSLI -o /dev/null -w '%{url_effective}' https://github.com/bsbofmusic/agent-mcp-go/releases/latest)
tag=${tag##*/}
mkdir "amg-$tag"
cd "amg-$tag"
release="https://github.com/bsbofmusic/agent-mcp-go/releases/download/$tag"
curl -fLO "$release/agent-mcp-go-$tag-linux-amd64.tar.gz"
curl -fLO "$release/checksums.txt"
sha256sum --ignore-missing -c checksums.txt
tar -xzf "agent-mcp-go-$tag-linux-amd64.tar.gz"
install -Dm755 agent-mcp-go "$HOME/.local/bin/agent-mcp-go"
```

### 2. Create a personal configuration

The packaged [config.example.json](config.example.json) uses `/home/amg` placeholders. This script resolves your actual home directory, creates `0700` workspace/state/Skills directories, and generates a `0600` owner token without overwriting existing files:

```sh
python3 - <<'PY'
import json, os, secrets
from pathlib import Path

os.umask(0o077)
home = Path.home().resolve()
config_dir = home / ".config/agent-mcp-go"
config_dir.mkdir(parents=True, exist_ok=True, mode=0o700)
config_path = config_dir / "config.json"
token_path = config_dir / "mcp-token"
if config_path.exists() or token_path.exists():
    raise SystemExit("Existing config/token found; review them instead of overwriting.")
config = json.loads(Path("config.example.json").read_text())
config.update({
    "listen": "127.0.0.1:3100",
    "work_root": str(home / "workspace"),
    "default_workdir": str(home / "workspace"),
    "state_dir": str(home / ".local/state/agent-mcp-go"),
    "skills_root": str(home / ".config/agent-mcp-go/skills"),
    "token_file": str(token_path),
    "public_url": "http://127.0.0.1:3100",
    "allowed_origins": [],
    "shared_mcp_bin": "",
    "executable_dirs": [],
})
for key in ("work_root", "state_dir", "skills_root"):
    Path(config[key]).mkdir(parents=True, exist_ok=True, mode=0o700)
with token_path.open("x") as f:
    f.write(secrets.token_hex(32) + "\n")
token_path.chmod(0o600)
with config_path.open("x") as f:
    json.dump(config, f, indent=2)
    f.write("\n")
config_path.chmod(0o600)
print("Configuration:", config_path)
PY
```

AMG expects literal absolute paths in JSON and does not expand `~` or `$HOME`.

### 3. Start and check health

```sh
"$HOME/.local/bin/agent-mcp-go" --config "$HOME/.config/agent-mcp-go/config.json"
```

In another terminal:

```sh
curl -fsS http://127.0.0.1:3100/healthz
```

For persistent background operation with cgroup memory guardrails (`MemoryHigh=400M`, `MemoryMax=800M`, `MemorySwapMax=512M`), see [systemd/agent-mcp-go.service.example](systemd/agent-mcp-go.service.example).

### 4. Connect a client

**Static Bearer header (CLI, desktop, or local clients):**

| Setting | Value |
| --- | --- |
| **URL** | `http://127.0.0.1:3100/mcp` (or `/mcp/stateless` if the client does not retain `Mcp-Session-Id`) |
| **Header** | `Authorization: Bearer <contents of mcp-token>` |

**Hosted web clients via OAuth 2.1 (Google Gemini Web, Claude Web, ChatGPT):**

1. Expose `127.0.0.1:3100` behind your HTTPS reverse proxy or tunnel, set `public_url` to that HTTPS origin, add the client origin to `allowed_origins`, and enable `"oauth": { "enabled": true }` in `config.json`.
2. In the client's custom MCP connector, enter `<public_url>/mcp/stateless` (recommended for Gemini Web) or `<public_url>/mcp`, and leave Client ID and Client Secret blank to use zero-credential Dynamic Client Registration.
3. Approve the consent prompt using your `mcp-token` file contents. Access and refresh tokens never expire server-side by default; `/oauth/revoke` (or replacing `<state_dir>/oauth/state.json` while stopped) still ends a grant immediately. Set `access_token_ttl_seconds` / `refresh_token_ttl_days` to a positive value if you want a bounded lifetime.

**Gemini Web connection checklist (battle-tested notes):**

- **Prefer `/mcp/stateless` over `/mcp`:** Gemini Web reconnects between turns and across new chats without reliably retaining `Mcp-Session-Id`, which can cause later turns to silently drop the toolset. Using `<public_url>/mcp/stateless` avoids session drift while keeping OAuth 2.1, `trusted` mode, and 46-bit shell session handles intact.
- **Use a dedicated subdomain (such as `https://amg.<your-domain>`), never a subpath:** OAuth discovery (`/.well-known/*`) and authorization endpoints (`/oauth/*`) must live at the origin root (`/`). Mounting AMG under a path prefix breaks standard RFC 9728/8414 discovery and `Origin` checks. A dedicated subdomain also isolates TLS, CORS, and proxy timeouts from other web apps.
- **Reverse proxy and CDN settings:** Terminate valid public TLS on the subdomain, disable response buffering, set proxy read timeouts to 600s-900s for long commands/transfers, and forward `Host`, `Authorization`, `Accept`, `Origin`, `Sec-Fetch-Site`, and `Mcp-Session-Id` untouched. If using Cloudflare, prefer DNS-only (gray cloud) or ensure WAF/Bot Fight Mode does not challenge `/.well-known/*`, `/oauth/register`, or `/mcp/stateless`.
- **Consent passkey, `trusted` mode, and explicit `scope`:** Allow browser popups for `gemini.google.com` and enter your local `mcp-token` (raw `<token>` or `Bearer <token>`) on AMG's consent page, not your Google password. On private single-owner hosts, set `"annotations_mode": "trusted"` to avoid repetitive per-call approval popups. In Gemini Web, select `@<App Name>` from the `@` menu when starting a task, and pass an explicit `scope` parameter when sharing `task_state` (`plan`/`note`) or `show_changes` state across stateless turns.
- **Large file transfers (`file_transfer action=prepare`, up to 300 MiB+):** Gemini Web does not push ChatGPT-style attachment objects to `file_transfer action=import`, and does not surface MCP file resources returned by `file_transfer action=export`. To exchange files automatically between Gemini's sandbox and your host, enable network access for Gemini's remote computer in Gemini settings so the sandbox can `PUT`/`PATCH` and `GET` directly against `file_transfer` capability URLs.

See [Gemini Web and OAuth clients](docs/integrations.md#gemini-web-and-oauth-clients) for full setup details and [Gemini repeated tool confirmations](docs/integrations.md#gemini-repeated-tool-confirmations) for host-side approval settings.

## Concurrent multi-agent operation

- **Per-scope state isolation:** Pass an explicit `scope` string so each agent gets serialized `task_state` (plan and notes) and `show_changes` state without colliding with parallel sessions. Anonymous sessions retain scratch state for 30 days before automatic cleanup.
- **Parallel repository edits:** Give each concurrent coding agent its own `git worktree` checkout and pass that path as `workdir` on `shell` calls.
- **Single-writer discipline:** Keep shared background services and `settings` calls under a single coordinator.

## Build from source and test

Requires **Go 1.26+**:

```sh
CGO_ENABLED=0 go test -count=1 ./...
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go build -buildvcs=false -trimpath -o agent-mcp-go .
```

Opt-in live integration tests require `AGENT_MCP_GO_CONFIG` pointing to a disposable test workspace (see [v1.2.3 release notes](docs/releases/v1.2.3.md#installation-and-verification)).

## Documentation

- [Configuration reference](docs/configuration.md): all fields, OAuth 2.1 options, resource limits, and systemd unit setup.
- [Client & ecosystem integrations](docs/integrations.md): Gemini Web, Claude Web, ChatGPT, local Skills, shared MCP CLI contract, and scope continuity.
- [Security model](docs/security.md): OS confinement, token handling, capability transfer URLs, and concurrency bounds.
- [Changelog](CHANGELOG.md) and [release notes](https://github.com/bsbofmusic/agent-mcp-go/releases/latest).

## License and acknowledgments

Released under the [MIT License](LICENSE). Workspace tool semantics and documentation structure draw inspiration from [Codex Free](https://github.com/hypnguyen1209/codex-free). The bundled review UI is adapted from Codex Free v1.9.1 (MIT, copyright © 2026 hypnguyen1209) and includes [Prism](https://prismjs.com/) (MIT, copyright © 2012 Lea Verou); notices are preserved in [assets/CODEXFREE-REVIEW-LICENSE.txt](assets/CODEXFREE-REVIEW-LICENSE.txt).
