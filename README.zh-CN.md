<div align="center">
  <img src="assets/amg-hero.webp" alt="AMG · Agent MCP Go" width="820">
  <br><br>
  <p>
    <a href="https://github.com/bsbofmusic/agent-mcp-go/releases/latest"><img src="https://img.shields.io/github/v/release/bsbofmusic/agent-mcp-go?style=flat-square&color=00ADD8&label=release" alt="最新发布"></a>
    <a href="https://github.com/bsbofmusic/agent-mcp-go/actions/workflows/ci.yml"><img src="https://img.shields.io/github/actions/workflow/status/bsbofmusic/agent-mcp-go/ci.yml?branch=main&style=flat-square&label=CI" alt="CI 状态"></a>
    <a href="go.mod"><img src="https://img.shields.io/github/go-mod/go-version/bsbofmusic/agent-mcp-go?style=flat-square&color=0F172A" alt="Go 版本"></a>
    <img src="https://img.shields.io/badge/Linux-amd64%20%C2%B7%20arm64-1E293B?style=flat-square" alt="Linux amd64 和 arm64">
    <a href="LICENSE"><img src="https://img.shields.io/badge/License-MITNC--1.0-red.svg?style=flat-square" alt="MIT + NO CLAUDE 许可证 (MITNC-1.0)"></a>
  </p>
  <p>
    <a href="README.md">English</a> · <strong>简体中文</strong>
  </p>
  <p>
    <a href="#快速开始">快速开始</a> ·
    <a href="#实测性能与稳定性">实测基准</a> ·
    <a href="#横向对比与边界">横向对比</a> ·
    <a href="#10-个核心工具">10 个工具</a> ·
    <a href="#可选生态集成">生态接入</a> ·
    <a href="#公版退役路线图">退役路线图</a> ·
    <a href="docs/security.md">安全模型</a>
  </p>
  <p>
    <strong>让任何 AI Agent 通过标准 MCP 满血操控一台带鉴权的工作主机。</strong><br>
    单个静态 Go 二进制（约 19 MB，<code>CGO_ENABLED=0</code>），内置文件沙箱、交互式 Shell、原生 Git、300 MiB+ 分片续传、OAuth 2.1 与按需 Skills/MCP 调度。
  </p>
</div>

> [!IMPORTANT]
> **Building with Grok（基于 Grok 构建）。** Grok Bot 已在生产环境中把 AMG 当作远程 MCP 服务器使用，走 Streamable HTTP：它连接公网 HTTPS 端点 `<public_url>/mcp`（或 `/mcp/stateless`），并在自定义连接器上用静态 `Authorization: Bearer <mcp-token>` 请求头鉴权。Grok Build 可以用静态请求头接入同一远程端点，也可以在本地通过 stdio 启动 AMG。详见 [接入 Grok Bot 与 Grok Build](#接入-grok-bot-与-grok-build)。

## 快速开始

> [!TIP]
> `init` 与 `--stdio` 需 **v4.2.0+**。安装 `ripgrep` 以启用 `search`/`find`（tree/glob），安装 `git` 以执行 Git 命令；缺少时 AMG 仍可正常启动，仅在启动时输出一次告警并在实际检索时按需提示。

### 1. 在 Linux 上安装（amd64 或 arm64）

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

### 2. 启动 HTTP 或本地 Stdio

**HTTP 模式（远程多 Agent 并发，全量 10 工具 + OAuth 2.1）：**

```sh
agent-mcp-go init --work-root "/path/to/workspace"   # 一键生成私有配置与 48 位随机令牌（0600）
agent-mcp-go                                         # 默认监听 127.0.0.1:3100
curl -fsSI http://127.0.0.1:3100/healthz             # 查看服务状态与 X-AMG-Version
```

**本地 Stdio 模式（零配置，支持多客户端并发不抢锁）：**

```json
{
  "command": "agent-mcp-go",
  "args": ["--stdio", "--work-root", "/path/to/workspace"]
}
```

<details>
<summary><strong>接入客户端（静态 Bearer、Grok Bot、Grok Build、Gemini 网页版、Claude、DSH、Codex、Cursor）</strong></summary>

- **静态 Bearer 请求头（CLI / 桌面端 / 本机）：** 端点填 `http://127.0.0.1:3100/mcp`（或 `/mcp/stateless`），请求头带 `Authorization: Bearer <mcp-token 内容>`。
- **云端 Web 客户端（OAuth 2.1 + PKCE + 免预注册 DCR）：** 通过独立子域名 HTTPS 反代暴露（切勿挂子路径），配置 `public_url`、`allowed_origins` 与 `"oauth": { "enabled": true }`，客户端连 `<public_url>/mcp/stateless`，Client ID/Secret 留空，同意页输入 `mcp-token` 即可。
- **Gemini 网页版实测要点：** 优先连 `/mcp/stateless` 避免会话漂移；个人主机建议开 `"annotations_mode": "trusted"`；反代关闭响应缓冲并将读超时设为 600-900s。**2,048 字符开局截断上限：** Gemini 网页端会在精确 2,048 字符处截断 MCP `initialize.instructions`；AMG 已移除内置冗长守则并将握手顺序设为 `Bootstrap context`（`bootstrap_files`，如 `AGENTS.md`）→ `Environment` → `Project instructions`（若有）→ `Available Skills`，把精炼工作约定与主机环境稳稳塞进首屏窗口内（`initialize_max_bytes` 按 UTF-8 字节计费，保持默认 64 KiB 即可，勿误调为 2048；完整技能目录按需调用 `skills(action=list)` 或 `brief`）。**如需双向直传二进制或 300 MiB 以内大文件**，请在 Gemini 网页版 **任务设置** 中打开 **「允许远程计算机访问网络」** 开关，开启后沙盒即可直连 AMG 的 `file_transfer` HTTP 通道完成上传与下载。
- **ChatGPT 网页版（停止维护）：** 本项目已停止对 ChatGPT 网页版的后续适配与维护。标准 MCP 客户端（Grok Bot、Grok Build、Gemini 网页版、Claude、Codex、Cursor、DSH 等 OAuth 2.1 / Bearer / stdio 宿主）继续保持积极支持。
- 五大主流客户端首连配置见 [docs/integrations.md](docs/integrations.md#first-http-connection)。

</details>

### 接入 Grok Bot 与 Grok Build

- **Grok Bot（远程 Streamable HTTP，静态 Bearer 请求头）：** Grok Bot 从自身后端访问远程 MCP 服务器，因此需按 [docs/integrations.md](docs/integrations.md#http-clients-and-ingress) 把 AMG 暴露在公网 HTTPS 源上。添加类型为 **Remote HTTPS** 的自定义连接器，服务器 URL 填 `<public_url>/mcp`（或 `<public_url>/mcp/stateless`），并添加 HTTP 请求头 `Authorization: Bearer <mcp-token 内容>`。令牌只填在该请求头字段里，不要发到聊天消息中。然后调用 `brief`（`{"sections":"time"}`）验证连接。
- **Grok Build（远程 HTTP 或本地 stdio）：** 远程接入可执行 `grok mcp add --transport http amg <public_url>/mcp --header "Authorization: Bearer ${AMG_TOKEN}"`，其中 `AMG_TOKEN` 为 `token_file` 去掉首尾空白后的内容；也可在 `~/.grok/config.toml` 中声明同一服务器。本地工作区可用 `grok mcp add amg -- agent-mcp-go --stdio --work-root /path/to/workspace`。用 `grok mcp list` 或 `grok mcp doctor amg` 检查。
- **OAuth 2.1 说明：** Grok Bot 与 Grok Build 都支持带 PKCE 的 OAuth 2.1，AMG 也内置可选的 OAuth 2.1 授权服务器。但 AMG 只在动态注册的每个 redirect URI 都是干净的 HTTPS URL 或 HTTP 回环 URL、且匹配 `oauth.allowed_redirect_uris` 时才接受注册。内置默认值覆盖 Google、Claude、ChatGPT 与回环回调，不包含 `https://grok.com/*`，并拒绝非 HTTPS 的自定义协议。静态 Bearer 请求头不依赖这份白名单，所以上面的接入方式采用它。

## 核心特点

- **官方 SDK 与标准库：** 直接基于官方 [`modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk)（Streamable HTTP、用于 stdio 的 `IOTransport`、OAuth 2.1 发现）与 Go 标准库 `os.OpenRoot` 沙箱构建。断点续传使用 AMG 定义的 HTTP `PATCH` 分片格式。运行 AMG 无需 Docker。
- **一台工作主机，任意客户端接入：** Grok Bot、Grok Build、Gemini 网页版、Claude、Codex、Cursor、DSH 等任意标准 MCP 客户端共用同一套工作区，握手期按需下发有界上下文（`AGENTS.md` / `CLAUDE.md`、Skills 索引与上游 MCP 发现）。
- **生产级稳定性与并发：** 原生适配多 Agent 并行 `git worktree`、独立 Shell yield 窗口、进程树强杀零孤儿、16 MiB 分片续传（SHA-256 + `409` 防覆盖）以及免重启 `settings` 热调参。

## 实测性能与稳定性

下表是 **v4.2.0** 代码版本的[历史压测记录](https://github.com/bsbofmusic/agent-mcp-go/commit/acad54fd647fec24af7a8e17e081ef5924c33b01)。10 个维度的 16 项对抗与高并发测试在单台 Linux `amd64` 主机上使用 `CGO_ENABLED=0` 的发布版二进制执行。检索压测需要在 `PATH` 中提供 `ripgrep`（`rg`）。

| 指标 | 实测结果 | 说明 |
| --- | --- | --- |
| 单静态二进制体积 | **约 19 MB** | 不含 `rg` 等外部工具 |
| 16 并发 320 次混合风暴 | **总耗时 0.19s · P50 7.8 ms · P99 20.7 ms** | `/mcp/stateless` 320/320 全过 |
| 全量压测前后内存与句柄 | **RSS 13.8 MB → 21.0 MB · FD 8 → 8** | 零句柄与协程泄漏 |
| 6.4 MB `ripgrep` 命中洪水 | **45.1 ms**（自动截断在 1 MiB 上限内） | 防止上下文撑爆与 OOM |
| 10 MB Shell 输出洪水与强杀 | **58.6 ms** · **0 孤儿进程** | 终止 Linux 进程组 |
| 恶意 `mkfifo` 管道读取拦截 | **0.6 ms** 拒绝返回 | 非阻塞打开，彻底杜绝服务端挂死 |
| 32 MiB 分片 `PATCH` 续传 | **SHA-256 100% 一致** | 含 `409` 防覆盖与 SSRF 拦截 |

## 横向对比与边界

| 能力维度 | **AMG** | 手写 SSH / Shell 包装 | 重型 Docker / K8s MCP 平台 | 本地 Stdio 脚本 |
| --- | :---: | :---: | :---: | :---: |
| 单个静态链接的 Linux 可执行文件 | 支持 | 部分 | 不支持 | 不支持（需 Node / Python） |
| 内核级 `os.OpenRoot` 文件沙箱防逃逸 | 支持 | 不支持 | 仅靠容器隔离 | 多为手写路径拼接 |
| 云端 Web 免配置 OAuth 2.1（PKCE + DCR） | 支持 | 不支持 | 需额外部署 IdP | 不支持 |
| 300 MiB+ 分片断点续传 + SHA-256 校验 | 支持 | 不支持 | 少见 | 不支持 |
| 按需 Skills 索引与渐进式上游 MCP 发现 | 支持 | 不支持 | 闭源企业版 / 偏重 | 不支持 |
| 多 Agent 并发 Shell 独立窗口与整树回收 | 支持 | 易留孤儿 | 较重 | 仅单客户端 |

> [!NOTE]
> **明确边界（Non-Goals）：** AMG 刻意**不做**通用上游 `stdio` 子进程托管、不做第三方配置自动导入器、不硬编码私域记忆库解析（SQLite / IWE / Obsidian / Mem0 通过标准 MCP 或磁盘归档对接），也不捆绑 Docker 或纯 Go 重写 `ripgrep`。

## 架构总览

<div align="center">
  <img src="assets/amg-open-architecture.svg" alt="AMG 架构总览" width="900">
</div>

## 10 个核心工具

HTTP 模式直接注册 10 个原生工具，无遗留别名或中间映射层（本地 `--stdio` 注册 6 个本机工作区核心工具：`shell`、`read_file`、`edit_file`、`find`、`search`、`brief`）。

| 工具 | 动作 / 模式 | 核心能力 |
| --- | --- | --- |
| `shell` | `exec`、`stdin`、`stop`、`argv` | 可恢复后台会话，输出超限时保留日志头尾（默认 32 KiB） |
| `read_file` | 文本、图片 | 带行号分页（默认 64 KiB），支持超长行续读和原生 MCP 图片块 |
| `edit_file` | `write`、`replace`、`batch` | 在 `os.OpenRoot` 内原子写入单文件，或一次替换最多 64 处唯一且不重叠的原文 |
| `find` | `list`、`tree`、`glob` | `os.OpenRoot` 沙箱边界；`tree`/`glob` 走原生 `ripgrep`（遵守 `.gitignore`） |
| `search` | grep | `ripgrep` 正则与上下文行，默认 50 条；`max_results: 0` 取消条数限制，`grouped: true` 按文件分组 |
| `skills` | `list`、`read` | 有序多目录 `skills_roots` 缓存、`os.OpenRoot` 附属文件读取与紧凑分页 |
| `mcp` | `sources`、`tools`、`schema`、`call` | 支持直连 `mcp_servers` 或 AgentGateway 发现、原生结果透传与单源故障隔离 |
| `brief` | `identity`、`skills`、`project`、`bootstrap`、`config`、`time` | 唯一只读状态入口；优先读 `AGENTS.md`，缺失时自动回退同目录 `CLAUDE.md` |
| `file_transfer` | `prepare`、`export`、`import` | 临时能力链接 HTTP 传输（默认上限 300 MiB）、16 MiB 分片 `PATCH`、SHA-256、`409` 防覆盖与 SSRF 拦截 |
| `settings` | 热调参、`reset` | 免重启实时调整运行限额；`reset` 保留已配置的 `mcp_servers` |

## 可选生态集成

AMG 可完全独立运行；需要共享 Skills、外部 MCP 服务或长期记忆时，按开放契约按需挂载：

| 能力 | 开放契约 | 推荐示例 |
| --- | --- | --- |
| **Skills** | [`skills_roots`](docs/integrations.md#local-skills)（兼容旧 `skills_root`） | 任意包含 `SKILL.md` 的目录树 |
| **外部 MCP 工具** | [`mcp_servers`](docs/integrations.md#explicit-upstream-mcp-servers) 或 [`agentgateway_admin_url`](docs/integrations.md#agentgateway-native-admin-api-contract) | 直连 Streamable HTTP 服务或 [AgentGateway](https://github.com/agentgateway/agentgateway) |
| **长期记忆** | `work_root` 内的 [磁盘归档](docs/integrations.md#task-continuity-and-memory) | [IWE](https://github.com/iwe-org/iwe)（Markdown 知识图谱） · [Obsidian](https://obsidian.md/) |

## 平台支持

AMG 服务端仅支持 Linux `amd64` 和 `arm64`。[CI](.github/workflows/ci.yml) 在两种架构的原生环境中运行全套回归测试。需要常驻运行时，可参考 [systemd 用户服务示例](docs/configuration.md#optional-user-service)。

AMG 用 `os.OpenRoot` 限定工作区访问范围，通过 `/proc/self/fd` 让 `rg` 搜索已打开的文件和目录。Shell 命令由 POSIX 进程组管理，文件加锁使用 `flock`，打开命名管道时使用 `O_NONBLOCK` 避免阻塞。

## 内置 AI Agent Skill

人类开发者看本页 README，AI Agent 可直接加载仓库内置的部署无关 Skill [`skills/agent-mcp-go/SKILL.md`](skills/agent-mcp-go/SKILL.md)（进阶参数配方见 [`references/tool-recipes.md`](skills/agent-mcp-go/references/tool-recipes.md)）：

```sh
cp -r skills/agent-mcp-go ~/.skills-manager/skills/   # 或复制到你的 Agent 扫描目录
```

## 公版退役路线图

AMG 坚持能用上游公版就不留自研代码。下表 6 项适配层在对应公版验收达标后即直接退役删除：

| # | 当前自研适配 | 退役验收条件与上游跟踪 |
| --- | --- | --- |
| 1 | AgentGateway dump 与 `# agw-desc` 解析 | 稳定版运行时 API 直接返回活跃路由 ID、路径与描述且不初始化后端。[AgentGateway #4724](https://github.com/agentgateway/agentgateway/issues/4724) · [PR #4808](https://github.com/agentgateway/agentgateway/pull/4808) |
| 2 | `initialize` Skills 摘要与本地 `skills` 工具 | [Skills 协议支持](https://github.com/modelcontextprotocol/go-sdk/pull/1238)（SEP-2640）已合入 Go SDK 主干，[v1.9.1](https://github.com/modelcontextprotocol/go-sdk/tree/v1.9.1) 发布包尚未包含。待稳定版发布且 Gemini、Claude 等目标客户端端到端跑通后退役本地工具。[ext-skills](https://github.com/modelcontextprotocol/ext-skills) · [文件系统提供方 PR #1240](https://github.com/modelcontextprotocol/go-sdk/pull/1240) |
| 3 | 上游 MCP 渐进式发现与转发 | 开源网关或 SDK 稳定支持按需 list/schema/call、原生结果透传与单源故障隔离（闭源企业版不计入）。[AgentGateway #1239](https://github.com/agentgateway/agentgateway/issues/1239) · [Tool modes](https://docs.solo.io/agentgateway/standalone/latest/mcp/tool-mode/) |
| 4 | 内置 OAuth 2.1 签发器与 DCR | 开源网关配合轻量 IdP 支持 CIMD 与 `iss` 校验（RFC 7591 DCR 在 `2026-07-28` 已标记废弃）；本机 Bearer 守门保留在 AMG。[2026-07-28 变更日志](https://modelcontextprotocol.io/specification/2026-07-28/changelog) · [SEP-2468](https://modelcontextprotocol.io/seps/2468-recommend-issuer-claim-for-auth) · [AgentGateway #4807](https://github.com/agentgateway/agentgateway/issues/4807) |
| 5 | 非交互 Shell 长任务轮询与回执 | Go SDK 与目标客户端稳定支持 `io.modelcontextprotocol/tasks`（[SEP-2663](https://modelcontextprotocol.io/seps/2663-tasks-extension)，取代旧版 SEP-1686）；交互 `stdin` 与进程树管理保留在 AMG。[Go SDK #1559](https://github.com/modelcontextprotocol/go-sdk/issues/1559) · [Go SDK #1335](https://github.com/modelcontextprotocol/go-sdk/issues/1335) |
| 6 | 16 MiB `PATCH` 分片续传帧层 | 标准协议（如 [tus](https://tus.io/protocols/resumable-upload)）适配现有沙箱链路，同时完整保留暂存、限额、整件 SHA-256 与 `409` 防覆盖。 |

### 未来公版原生演进清单（MCP `2026-07-28`+）

后续版本按“单二进制小钢炮、优先吃公版不做自研”原则排定优先级，下次升级可直接对照本表推进：

| 优先级 | 公版能力与规范 | 演进策略与落地时机 |
| --- | --- | --- |
| **1 · 优先白嫖** *(纯公版、零新增工具)* | **无状态核心协议**（SEP-2575 / SEP-2567 + `server/discover`）、**列表缓存提示**（SEP-2549 `ttlMs` / `cacheScope`）、**HTTP 标准路由头**（SEP-2243 `Mcp-Method` / `Mcp-Name`）与 **W3C Trace Context**（SEP-414）、**OAuth CIMD + `iss`**（[SEP-2468](https://modelcontextprotocol.io/seps/2468-recommend-issuer-claim-for-auth)）、内联 **`notifications/progress`**（[Progress 规范](https://modelcontextprotocol.io/specification/2026-07-28/basic/patterns/progress)） | [`go-sdk v1.7.0+`](https://github.com/modelcontextprotocol/go-sdk) 与 [MCP `2026-07-28`](https://modelcontextprotocol.io/specification/2026-07-28/changelog) 已就绪。可统一无状态入口、减少重复拉取 schema 的开销、增强反代观测与限流，并在客户端携带 `progressToken` 时原生推送长命令进度。 |
| **2 · 用公版做减法** *(官方扩展)* | **Skills 扩展**（`io.modelcontextprotocol/skills`，[SEP-2640](https://github.com/modelcontextprotocol/ext-skills)）、**Tasks 扩展**（`io.modelcontextprotocol/tasks`，[SEP-2663](https://modelcontextprotocol.io/seps/2663-tasks-extension)）、**无状态多轮交互 MRTR**（SEP-2322 `input_required`） | `go-sdk/extensions/skills` 已合入主干，AMG 固定使用的 SDK v1.9.1 尚未包含。Tasks 进展见 [Go SDK #1559](https://github.com/modelcontextprotocol/go-sdk/issues/1559)。待 Go SDK 与主流宿主稳定后接入，直接退役本地适配层并获得标准二次确认流。 |
| **3 · 持续观望** | **Events 扩展**（[SEP-3415](https://modelcontextprotocol.io/seps/3415-events-extension)） | 2026 年 11 月定稿，用于订阅构建、测试完成或文件变更等异步事件。待 Go SDK 与宿主支持后再接入。 |
| **4 · 明确不做** | 已废弃的 **Roots / Sampling / Logging**（SEP-2577）、偏前端卡片的 **MCP Apps**（SEP-1865）、**自研批量文件 DSL**、**强绑定 AgentGateway 为必选底座** | 守住小钢炮边界：多文件操作靠客户端并行 `tools/call` 或 `shell`；AgentGateway 保持为可选的多服聚合外挂网关，不破坏单二进制独立运行。 |

**长期不退役的 AMG 内核：** 带鉴权的宿主机工作区执行（`os.OpenRoot` 文件边界、有界 `ripgrep` 检索、POSIX 进程组管理、安全暂存提交与免重启热调参）。

<details>
<summary><strong>公版 Go 模块与原生平台能力清单（版本号以 go.mod 为唯一真值）</strong></summary>

| 能力 | 公版来源 | 用途 |
| --- | --- | --- |
| MCP 协议与传输 | [`modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk) | Server、用于 stdio 的 `IOTransport`、Streamable HTTP、`auth.RequireBearerToken`、OAuth 元数据 |
| 工具契约 Schema | [`google/jsonschema-go`](https://github.com/google/jsonschema-go) | 从 Go 结构体派生并校验工具输入输出 Schema |
| YAML 解析 | [`go.yaml.in/yaml/v3`](https://github.com/yaml/go-yaml) | 解析 `SKILL.md` frontmatter |
| 限流 | `golang.org/x/time/rate` | OAuth 令牌桶限流 |
| 宿主机原生能力 | Go `os.Root`、`os/exec`、`log/slog`、原生 `git` 与 `ripgrep` | 文件沙箱、进程执行、结构化日志、Git 协作与代码检索 |

</details>

## 从源码构建

在 Linux 上使用 **Go 1.26+** 构建。运行全套测试需要 `PATH` 中有 `git` 和 `rg`（ripgrep）。

```sh
CGO_ENABLED=0 go test -count=1 ./...  # Linux 全量测试
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go build -buildvcs=false -trimpath -o agent-mcp-go .
```

## 文档导航与许可证

- [配置参考](docs/configuration.md) · [客户端与生态接入](docs/integrations.md) · [安全模型](docs/security.md) · [安全策略](SECURITY.md) · [贡献指南](CONTRIBUTING.md) · [变更日志](CHANGELOG.md)
- [AMG v4.4.0](https://github.com/bsbofmusic/agent-mcp-go/blob/v4.4.0/LICENSE) 按 MIT 许可证发布。AMG v4.4.1 使用 [MIT + NO CLAUDE 许可证 (MITNC-1.0)](LICENSE)（`SPDX-License-Identifier: LicenseRef-MITNC-1.0`）。补丁语法与工作空间工具语义参考了 [Codex Free](https://github.com/hypnguyen1209/codex-free)（MIT 许可），详见 [NOTICE](NOTICE)。
