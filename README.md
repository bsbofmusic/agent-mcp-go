# AMG · Agent MCP Go

**English** | [简体中文](README.zh-CN.md)

**Give any AI agent a full-powered workspace over standard MCP.** One Go binary turns a Linux, macOS, or Windows host into an authenticated remote execution environment with files, Shell, Git, chunked transfers, and dynamic Skill/MCP orchestration.

**Upstream-Standard · Unified Orchestration · Full-Powered Execution**

![AMG architecture: compatible MCP agents connect to the standalone core, with open extension contracts for Skills, external MCP routes, and workspace memory](assets/amg-open-architecture.svg)

[Quick start](#quick-start) · [Core pillars](#why-amg) · [10 tools](#full-powered-workspace-capabilities) · [Integrations](#optional-integrations) · [Configuration](docs/configuration.md) · [Security](docs/security.md) · [Release Notes](https://github.com/bsbofmusic/agent-mcp-go/releases/latest)

## Why AMG

Most remote agent setups either wrap fragile shell scripts in custom protocols or force you to deploy a heavy multi-service stack just to edit a file. AMG takes the opposite approach:

1. **Upstream-Standard, Zero Reinvented Wheels**
   - Built directly on the official Go MCP SDK (`github.com/modelcontextprotocol/go-sdk`), standard Streamable HTTP (`/mcp` stateful and `/mcp/stateless`), and standard OAuth 2.1 + PKCE (`S256`) + RFC 7591 Dynamic Client Registration + RFC 9728/8414 discovery.
   - Compiles into a single Go binary with `CGO_ENABLED=0`. Command execution uses the host shell and the native `git` and `rg` (ripgrep) binaries.
   - Exposes open file and HTTP contracts (`skills_root`, `agentgateway_admin_url`, on-disk archive) instead of proprietary glue. Run it standalone or plug in your own tools with zero daemon sprawl.

2. **Unified Orchestration Across Agents and Ecosystems**
   - **One workspace, any client:** Connect ChatGPT, Gemini Web, Claude, Doubao Work, Qoder, or any MCP-compatible web, desktop, or CLI agent to the same workspace.
   - **Single source of truth, zero duplicate registries:** AMG never mirrors external catalogs or runs stale background indexers. At `initialize`, it sends a bounded, compact Skills index (`skill_index_entry_bytes` / `skill_index_max_bytes`) alongside workspace `AGENTS.md` and optional `bootstrap_files`, then loads full Skill bodies through `skills` and live external MCP schemas through `mcp` strictly on demand. Changes to Skills or upstream MCP routes take effect on the very next call with zero restarts.
   - **Multi-agent concurrency:** Multiple agents can hit one server simultaneously without colliding on `git worktree` checkouts; concurrent shell calls run independently without blocking each other's yield windows.

3. **Full-Powered Execution, Hardened for Production**
   - **10 workspace tools, registered directly:** `shell`, `read_file`, `edit_file`, `find`, `search`, `skills`, `mcp`, `brief`, `file_transfer` and `settings`. Each one takes a single `action`/`mode` discriminator plus flat parameters, so a model picks a verb instead of guessing between overlapping names. Resumable Shell sessions with 46-bit float-safe handles, atomic file write and unique literal replace inside `os.Root`, and chunked transfers up to 300 MiB (16 MiB PATCH chunks with sliding idle deadlines and automatic ticket renewal, server-side SHA-256, no-clobber default) all live behind those 10 names.
   - **Zero-friction hosted client sign-in:** Built-in OAuth 2.1 server whose access and refresh tokens never expire server-side by default (both TTLs default to `0`; a positive TTL remains available as an optional limit), non-rotating refresh tokens, a one-year `expires_in` compatibility hint so no client invents a short lifetime of its own, CORS preflight support, and configurable `annotations_mode` (`default` semantic hints vs. `trusted` low-friction mode for private single-owner hosts) so browser clients like Gemini Web connect with empty Client ID/Secret and run smoothly.
   - **Fast and bounded under load:** Built-in file operations use `os.OpenRoot`. Linux uses a descriptor-bound search directory and unlinked ripgrep include filters. Concurrent Shell calls have independent yield windows, and runtime limits can be changed through `settings` without a restart.

## Public modules and native capabilities

AMG is built on public wheels, not on reimplementations. Every row below is either a public Go module AMG links against or a native capability it calls directly; nothing in this table is a bespoke protocol, framing layer, or replacement scheduler.

| Capability | Public source | What AMG uses it for |
| --- | --- | --- |
| MCP protocol, transports, auth middleware | [`modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk) | Server, Streamable HTTP (`/mcp` stateful, `/mcp/stateless`), `auth.RequireBearerToken`, `oauthex` discovery and resource-metadata types. AMG adds handlers and policy, never a second protocol implementation. |
| JSON Schema for tool contracts | [`google/jsonschema-go`](https://github.com/google/jsonschema-go) | Deriving each tool's input and output schema from its Go struct, and validating the advertised contract in tests. |
| YAML parsing | [`yaml/go-yaml`](https://github.com/yaml/go-yaml) (`go.yaml.in/yaml/v3`), the YAML organization's maintained, drop-in continuation of the archived `go-yaml/yaml` | Reading `SKILL.md` frontmatter for the canonical Skills index. |
| Token-bucket rate limiting | [`golang.org/x/time/rate`](https://pkg.go.dev/golang.org/x/time/rate) | Bounding OAuth registration, consent-ticket, and passkey attempts. |
| Windows system calls | [`golang.org/x/sys/windows`](https://pkg.go.dev/golang.org/x/sys/windows) | Native Job Objects, file locks, stdin pipes, and token ACL checks. |

**Native platform capabilities.** AMG deliberately consumes the platform instead of wrapping it:

| Capability | Provided by | Used for |
| --- | --- | --- |
| `os.Root` confinement | Go standard library (`os`) | Filesystem sandboxing for `find`, `read_file`, `edit_file`, `skills`, and workspace writes; symlink escapes are refused by the runtime, not by a hand-rolled path checker. |
| Process execution | Go standard library (`os/exec`) | Spawning the platform shell or a binary directly, with process-tree termination. |
| Git | the host's native `git` | Invoked directly through `shell` for status, diffs, commits, and `git worktree` workflows — never reimplemented or wrapped. |
| File search and traversal | [`ripgrep`](https://github.com/BurntSushi/ripgrep) (`rg`), a required host binary | `search`, `find(mode=glob)`, and `find(mode=tree)` use ripgrep's traversal, `.gitignore` handling, glob matching, regex engine, and binary-file detection. AMG validates the target, bounds results, and runs ripgrep without `--follow`. |
| Structured logging | Go standard library (`log/slog`) | One JSON object per line on stderr (collected by journald), including the MCP SDK's own logger at WARN and above. |

**Dynamic public consumption.** Two integrations are discovered at runtime, not vendored: the **Skills Manager** library through the `skills_root` directory contract, and **AgentGateway**-owned MCP routes directly through AgentGateway's native Admin API (`agentgateway_admin_url`). AMG holds no copy of either catalogue and no index of them.

**Version truth is `go.mod`, and only `go.mod`.** This README lists modules and responsibilities on purpose and carries no version numbers, so the documentation cannot drift from the dependency graph. Before every release the maintainer runs `go list -m -u` and moves each direct module to its latest stable version, recording the frozen snapshot in the changelog and release notes; see the [latest release notes](https://github.com/bsbofmusic/agent-mcp-go/releases/latest) for the current one. When a public module covers a capability adequately, AMG takes the upgrade instead of growing a local fork.

## Full-powered workspace capabilities

AMG advertises 10 tools, each registered directly with its own handler. There is no projection layer and no second surface to switch between. The running server reports its own version in the first line of `brief(sections=config)` and in the `X-AMG-Version` header of `/healthz`; `tools/list` is the live surface:

| Tool | Covers | Highlights |
| --- | --- | --- |
| `shell` | exec, stdin, stop, argv | Platform shell, configurable yield windows, resumable background sessions, process-tree termination, direct argv execution |
| `read_file` | text, image | Line-bounded numbered reads and native MCP image blocks, chosen by extension; binary content under a text name is refused with an error |
| `edit_file` | write, replace | Atomic whole-file write and unique literal text replace inside `os.Root` |
| `find` | list, tree, glob | `os.OpenRoot` confinement; tree and glob run on ripgrep (gitignore-aware, generated/vendor directories skipped), list shows the raw single-level directory |
| `search` | grep | ripgrep regex (Rust syntax), ignore-aware include filters, case folding, context lines, binary-file skipping, bounded results |
| `skills` | list, read | Cached Skills metadata, `os.OpenRoot`-confined support file reads, `limit`/`compact` |
| `mcp` | sources, tools, schema, call | Live upstream MCP module discovery with compact `params` signatures, direct Streamable HTTP tools/schema/call and native result passthrough; no second registry |
| `brief` | identity, skills, project, bootstrap, config, time | One read-only status entry, sectioned so the full catalogue is paid only on request |
| `file_transfer` | prepare, export, import | Capability-URL HTTP upload/download up to `max_file_bytes` (300 MiB default), 16 MiB PATCH chunks with sliding idle timeouts and per-chunk ticket renewal, server-side SHA-256, no-clobber default (`409` unless `overwrite=true`); `import` fetches a file object's public HTTPS URL (private, loopback, link-local and reserved addresses refused) or a `staged:<name>` file |
| `settings` | hot tuning | Every tunable limit with `reset`, read back through `brief(sections=config)` |

These 10 tools are registered directly, each with its own handler — there is no projection layer and no legacy alias surface. Older tool names (including `show_changes` and `task_state`, removed in v3.0.0) are gone; Git diffs and status run directly via `shell`, and durable notes live in your workspace or memory archive. Rolling back a release means deploying the previous binary or Nix generation, not flipping a runtime switch.

## Bundled agent Skill

The repository ships a deployment-neutral Agent Skill at [`skills/agent-mcp-go/SKILL.md`](skills/agent-mcp-go/SKILL.md). It teaches a model to discover the live catalogue first, then use the merged action/mode tools, the dynamic parameters (`brief` sections, `skills` paging, `edit_file` unique replace, `settings` hot tuning) and chunked transfer. It hardcodes no tool count and no host detail, so it works against any AMG deployment:

```sh
cp -r skills/agent-mcp-go ~/.skills-manager/skills/   # or any directory your client scans
```

Deeper parameter recipes live in [`skills/agent-mcp-go/references/tool-recipes.md`](skills/agent-mcp-go/references/tool-recipes.md).

## Optional integrations

AMG runs completely standalone. When you want shared Skills, external MCP servers, or cross-session memory, connect any provider that satisfies these open contracts:

| Capability | Open integration contract | Recommended example |
| --- | --- | --- |
| **Skills** | [`skills_root`](docs/integrations.md#local-skills): local directory of `SKILL.md` packages | Skills Manager |
| **External MCP tools** | [`agentgateway_admin_url`](docs/integrations.md#agentgateway-native-admin-api-contract): native AgentGateway Admin API `/config_dump` HTTP endpoint | [AgentGateway](https://github.com/agentgateway/agentgateway) |
| **Persistent memory** | [On-disk archive](docs/integrations.md#task-continuity-and-memory): Markdown and transcript archive inside `work_root` | [Obsidian](https://obsidian.md/) + [AgentsView](https://github.com/kenn-io/agentsview) |

AMG does not install, bundle, or manage these providers. Leaving `skills_root` or `agentgateway_admin_url` empty keeps the core workspace server completely self-contained.

## Platform support

| Tier | Targets | Platform behavior |
| --- | --- | --- |
| **1 · Linux** | `amd64`, `arm64` | Full Linux regression suite. `os.OpenRoot`, descriptor-bound ripgrep cwd and unlinked filters via `/proc/self/fd`, stat-based Skills cache, POSIX process groups, `flock`, and `O_NONBLOCK` for FIFO-safe opens. The example systemd unit targets Linux. |
| **2 · macOS** | `amd64`, `arm64` | Native smoke tests. POSIX `sh`/`bash`, process groups, `flock`, nonblocking opens, and a stat-based Skills cache using Darwin timestamps. |
| **2 · Windows** | `amd64`, `arm64` | Native smoke tests on local NTFS. Use `cmd.exe` syntax for Shell `exec` or use `argv` for direct execution. Job Objects manage the process tree, deadline-aware pipes carry stdin, and `LockFileEx` guards the transfer ledger. Skills read bounded frontmatter to check the cache. Built-in file operations use `os.Root` and check regular-file types. |

On macOS and Windows, directory search rechecks the opened directory's identity before passing its path to ripgrep. A concurrent local rename can still race ripgrep's directory change, so use a trusted local workspace. Explicit file searches use the verified file as stdin. Include filters are temporary named files in the server account's temp directory. AMG deletes them when the command returns. Forced termination may leave a file containing the include pattern. Use a private temp directory.

On Windows, `edit_file` replacements and explicit transfer overwrites require the existing regular file and the staged file to have matching ownership and access rules. If a file has a different ACL from the new file inherited from its parent, AMG reports the conflict and preserves the original.

## Quick start

Install `ripgrep` and `git` on the server. AMG requires `rg` at startup. Use a dedicated unprivileged account, since an authenticated client has that account's execution authority. See the [security model](docs/security.md).

### 1. Install

**macOS (Homebrew)** and **Windows (Scoop)**. These commands become available with the v4.1.0 release. Homebrew builds the tagged source and Scoop verifies the selected Windows archive. Both install `git` and `ripgrep` as dependencies.

```sh
brew tap bsbofmusic/agent-mcp-go https://github.com/bsbofmusic/agent-mcp-go && brew install bsbofmusic/agent-mcp-go/agent-mcp-go
```

```powershell
scoop install https://github.com/bsbofmusic/agent-mcp-go/releases/latest/download/agent-mcp-go.json
```

**Linux (tarball)**. Choose the release matching your CPU and verify it before installing. The amd64 archive exists in earlier releases. The arm64 archive starts with v4.1.0.

```sh
set -eu
case "$(uname -m)" in
  x86_64) arch=amd64 ;;
  aarch64) arch=arm64 ;;
  *) echo 'Unsupported CPU architecture' >&2; exit 1 ;;
esac
# Resolve the newest published release; GitHub redirects /releases/latest to its tag.
tag=$(curl -fsSLI -o /dev/null -w '%{url_effective}' https://github.com/bsbofmusic/agent-mcp-go/releases/latest)
tag=${tag##*/}
mkdir "amg-$tag"
cd "amg-$tag"
release="https://github.com/bsbofmusic/agent-mcp-go/releases/download/$tag"
archive="agent-mcp-go-$tag-linux-$arch.tar.gz"
curl -fLO "$release/$archive"
curl -fLO "$release/checksums.txt"
awk -v name="$archive" '$2 == name' checksums.txt | sha256sum -c -
tar -xzf "$archive"
install -Dm755 agent-mcp-go "$HOME/.local/bin/agent-mcp-go"
```

To install from a macOS or Windows archive, pick `darwin-*.tar.gz` or `windows-*.zip` and check its entry in `checksums.txt` with `shasum -a 256` or `Get-FileHash -Algorithm SHA256` before extraction. The archives are on the [release page](https://github.com/bsbofmusic/agent-mcp-go/releases/latest).

### 2. Create a personal configuration

On Windows, follow the [PowerShell configuration example](docs/configuration.md#first-run-on-windows) to create a private ACL, generate the token, and start AMG.

On Linux or macOS, run the Python 3 setup below from the extracted archive directory. If using Homebrew, first copy `$(brew --prefix bsbofmusic/agent-mcp-go/agent-mcp-go)/share/agent-mcp-go/config.example.json` into the current directory. The script creates private directories and a `0600` token without overwriting an existing configuration.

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
    "agentgateway_admin_url": "",
    "agentgateway_config_path": "",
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
agent-mcp-go --config "$HOME/.config/agent-mcp-go/config.json"
```

On Linux, add `$HOME/.local/bin` to `PATH` or run the binary there directly.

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
- **Consent passkey and `trusted` mode:** Allow browser popups for `gemini.google.com` and enter your local `mcp-token` (raw `<token>` or `Bearer <token>`) on AMG's consent page, not your Google password. On private single-owner hosts, set `"annotations_mode": "trusted"` to avoid repetitive per-call approval popups. In Gemini Web, select `@<App Name>` from the `@` menu when starting a task.
- **Large file transfers (`file_transfer action=prepare`, up to 300 MiB+):** Gemini Web does not push ChatGPT-style attachment objects to `file_transfer action=import`, and does not surface MCP file resources returned by `file_transfer action=export`. To exchange files automatically between Gemini's sandbox and your host, enable network access for Gemini's remote computer in Gemini settings so the sandbox can `PUT`/`PATCH` and `GET` directly against `file_transfer` capability URLs.

See [Gemini Web and OAuth clients](docs/integrations.md#gemini-web-and-oauth-clients) for full setup details and [Gemini repeated tool confirmations](docs/integrations.md#gemini-repeated-tool-confirmations) for host-side approval settings.

## Concurrent multi-agent operation

- **Parallel repository edits:** Give each concurrent coding agent its own `git worktree` checkout and pass that path as `workdir` on `shell` calls (or `directory` on `brief`).
- **Single-writer discipline:** Keep shared background services and `settings` calls under a single coordinator.

## Build from source and test

Requires **Go 1.26+**:

```sh
CGO_ENABLED=0 go test -count=1 ./...
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go build -buildvcs=false -trimpath -o agent-mcp-go .
```

Opt-in live integration tests require `AGENT_MCP_GO_LIVE=1` and `AGENT_MCP_GO_CONFIG` pointing to a disposable test workspace (`CGO_ENABLED=0 go test -run 'TestLive' .`; see `scripts/verify-gemini-web.sh` for public endpoint verification).

## Upstream replacements and long-term core

Each adapter can be removed when the upstream replacement passes the listed acceptance condition.

| Adapter | Retirement condition |
| --- | --- |
| AgentGateway dump and `# agw-desc` parsing | A stable runtime API returns active route IDs, paths, and descriptions without initializing backends. [AgentGateway #4724](https://github.com/agentgateway/agentgateway/issues/4724) |
| Skills summaries at `initialize` and local `skills` discovery | The stable Go SDK ships SEP-2640 and a filesystem provider that reads the existing Skill tree. Target clients such as ChatGPT and Gemini must discover Skills and read supporting files end to end. [Skills extension](https://modelcontextprotocol.io/extensions/skills/overview.md), [SDK protocol](https://github.com/modelcontextprotocol/go-sdk/pull/1238), [filesystem provider](https://github.com/modelcontextprotocol/go-sdk/pull/1240) |
| Progressive upstream MCP discovery | A stable open-source gateway or SDK offers on-demand list/schema/call, native result passthrough, and per-route failure isolation. AgentGateway's Enterprise tool modes do not meet the open-source criterion. [AgentGateway tool modes](https://docs.solo.io/agentgateway/standalone/latest/mcp/tool-mode/) |
| Built-in OAuth issuance | An open-source gateway and IdP can handle the target clients' sign-in, refresh, and revocation with correct audience and principal binding, including CIMD or required registration compatibility. The owner bearer and resource access checks stay in AMG. [MCP client registration](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization/client-registration.md) |
| Non-interactive Shell task polling and receipts | Stable MCP Tasks support in the Go SDK and target clients covers polling, cancellation, and result recovery. Interactive stdin, process-tree management, and execution limits stay in AMG. [MCP Tasks extension](https://modelcontextprotocol.io/extensions/tasks/overview.md), [Go SDK #1335](https://github.com/modelcontextprotocol/go-sdk/issues/1335) |
| Resumable transfer framing | A standard transport such as tus fits the existing client flow and preserves staging, limits, whole-file SHA-256, and no-clobber commits. A resumable wire format alone does not provide these checks. [tus resumable upload protocol](https://tus.io/protocols/resumable-upload) |

AMG's long-term core is the authenticated host workspace: file confinement with `os.OpenRoot`, bounded ripgrep search, execution and process lifecycles, safe file transfer and staging, and settings that take effect without a restart.

## Documentation

- [Configuration reference](docs/configuration.md): all fields, OAuth 2.1 options, resource limits, and systemd unit setup.
- [Client & ecosystem integrations](docs/integrations.md): Gemini Web, Claude Web, ChatGPT, local Skills, shared MCP CLI contract, and concurrent worktrees.
- [Security model](docs/security.md): OS confinement, token handling, capability transfer URLs, and concurrency bounds.
- [Changelog](CHANGELOG.md) and [release notes](https://github.com/bsbofmusic/agent-mcp-go/releases/latest).

## License and acknowledgments

Released under the [MIT License](LICENSE). Patch grammar and workspace tool semantics draw inspiration from [Codex Free](https://github.com/hypnguyen1209/codex-free) (MIT, copyright © 2026 hypnguyen1209); see [NOTICE](NOTICE).
