# AMG · Agent MCP Go

[English](README.md) | **简体中文**

**让任意 AI Agent 通过标准 MCP 接管一台满血 Linux 工作空间。** 单个静态编译的 Go 二进制文件，即可把主机变成带完整鉴权的远程执行底座，覆盖文件操作、交互式 Shell、Git 协作、分块文件传输与动态 Skill/MCP 统综调度。

**公版标准 · 统综调度 · 满血执行**

![AMG 架构：兼容 MCP 的 Agent 接入独立执行核心，通过开放契约按需挂载 Skills、外部 MCP 路由与工作区记忆](assets/amg-open-architecture.svg)

[快速开始](#快速开始) · [核心架构](#核心理念公版统综满血) · [12 个工具](#满血工具矩阵12-个工具) · [开放生态](#开放扩展与推荐生态) · [配置说明](docs/configuration.md) · [安全模型](docs/security.md) · [最新发行说明](https://github.com/bsbofmusic/agent-mcp-go/releases/latest)

> 本页为英文 [README](README.md) 的简体中文版。配置字段与协议细节以对应原始文档为准；修改英文 README 时同步更新本页。

## 核心理念：公版 · 统综 · 满血

大多数远程 Agent 方案要么用脆弱的胶水脚本硬套自定义协议，要么为改几个文件就强迫部署一整套重型微服务栈。AMG 走的是另一条路：

1. **公版底座，零重复造轮子**
   - 直接基于官方 Go MCP SDK（`github.com/modelcontextprotocol/go-sdk`）、标准 Streamable HTTP 传输协议（有状态 `/mcp` 与无状态 `/mcp/stateless`）以及标准 OAuth 2.1 + PKCE（`S256`）+ RFC 7591 动态客户端注册（DCR）+ RFC 9728/8414 自动发现构建，不魔改协议。
   - 编译为单个 `CGO_ENABLED=0` 静态二进制，全库仅 4 个直接 Go 依赖（`go-sdk`、`jsonschema-go`、`yaml.v3`、`x/time/rate`），底层直接调用系统 POSIX Shell（`os/exec`）与原生 `git`、`rg`（ripgrep）二进制。
   - 对外只暴露干净的文件与 CLI 开放契约（`skills_root`、`shared_mcp_bin`、磁盘归档），不捆绑外部组件。单二进制即可独立运行，也能随时接入你现有的工具链。

2. **统综调度，单一真源不分裂**
   - **一个工作空间，多端通用：** 同时兼容 ChatGPT、Gemini 网页版、Claude、豆包工作（Doubao Work）、Qoder 以及各类支持 Streamable HTTP 的桌面端或 CLI Agent，不绑定任何模型厂商。
   - **单一真源，动态按需加载：** AMG 绝不镜像外部目录，也不养后台同步守护进程。握手初始化（`initialize`）时只下发有界紧凑的 Skills 索引（由 `skill_index_entry_bytes` 与 `skill_index_max_bytes` 控制预算）以及工作区 `AGENTS.md`、可选 `bootstrap_files`；只有模型真正需要时才通过 `skills` 按需读取 Skill 全文，或通过 `mcp` 实时查询外部 MCP 路由与 Schema。Skill 正文或上游路由一改，下一次调用立刻生效，无需重启服务。
   - **多 Agent 并发与隔离：** 支持多个 Agent 并发连接同一台 AMG 实例。按 `scope` 划分的互斥锁隔离各自的任务计划、笔记和跨连接交接状态；按仓库加锁并结合按 scope 隔离的 Git 引用（`refs/amg/review/*`）隔离变更审查；配合 `git worktree` 可让多个并发 Agent 在同一仓库并行改代码而不互相覆盖。

3. **满血执行，生产级稳态加固**
   - **开箱即用 12 个工具（直接注册）：** `shell`、`read_file`、`edit_file`、`find`、`search`、`show_changes`、`skills`、`mcp`、`brief`、`task_state`、`file_transfer`、`settings`。每个工具只有一个 `action`/`mode` 判别器加扁平参数，模型选动词而不是在几十个近义名字里猜。后台 Shell 会话（46 位浮点安全句柄）、带 `dry_run` 预检与回滚的原子补丁、300 MiB 分块传输（16 MiB PATCH 分片、服务端 SHA-256、默认防覆盖）、MCP 变更审查界面，全部收在这 12 个名字之下。
   - **网页端零门槛丝滑授权：** 内置 OAuth 2.1 授权服务器，Access Token 与 Refresh Token 服务端默认均不设有效期（两个 TTL 默认均为 `0`，仍保留正数作为可选限时旋钮），Refresh Token 不轮换，并在响应中附带一年期 `expires_in` 兼容提示值以避免客户端自行脑补短 TTL，完整支持浏览器 CORS 预检，并提供 `annotations_mode` 切换（标准风险语义 `default` 与私有单人部署免频繁弹窗的 `trusted` 模式）。Gemini 网页版等托管客户端无需预先填写 Client ID/Secret 即可零配置动态注册并流畅执行。
   - **高负载下依然快、稳、有界：** `os.OpenRoot` 目录沙箱阻断符号链接越界；Skills 缓存通过 `(inode, size, mtime, ctime)` stat 快路径实现命中零文件打开；变更审查基线内置超时与大仓库跳过白名单（`review_baseline_timeout_seconds` 与 `review_baseline_skip_paths`），遇到数 GB 超大仓库时自动降级为 `HEAD^{tree}`，绝不拖死进程；并发 Shell 不再互相排在对方的 yield 窗口后面；运行时参数通过 `settings` 热更新无需重启。工具表面就是这 12 个直接注册的工具，不存在第二套旧工具面，也没有任何运行时工具面开关；需要回滚时，回退到上一个二进制或上一个 Nix 代际即可。

## 公版模块与原生能力登记表

AMG 建立在公版轮子之上，不重复造轮子。下表每一行要么是 AMG 直接链接的公版 Go 模块，要么是直接调用的原生能力；这里没有自研协议、自研帧格式，也没有替代调度器。

| 能力 | 公版来源 | AMG 用它做什么 |
| --- | --- | --- |
| MCP 协议、传输、鉴权中间件 | [`modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk) | Server、Streamable HTTP（有状态 `/mcp` 与无状态 `/mcp/stateless`）、`auth.RequireBearerToken`、`oauthex` 发现与资源元数据类型。AMG 只补 handler 与策略，绝不另写一套协议实现。 |
| 工具契约的 JSON Schema | [`google/jsonschema-go`](https://github.com/google/jsonschema-go) | 从 Go 结构体推导每个工具的入参与出参 schema，并在测试中校验对外公布的契约。 |
| YAML 解析 | [`yaml/go-yaml`](https://github.com/yaml/go-yaml)（`go.yaml.in/yaml/v3`，YAML 官方组织维护的 Drop-in 延续版，接替已归档的 `go-yaml/yaml`） | 读取 `SKILL.md` frontmatter，构建规范 Skills 索引。 |
| 令牌桶限流 | [`golang.org/x/time/rate`](https://pkg.go.dev/golang.org/x/time/rate) | 约束 OAuth 注册、同意票据与口令尝试频率。 |

**原生系统能力。** AMG 刻意直接消费平台能力，而不是再包一层：

| 能力 | 提供方 | 用途 |
| --- | --- | --- |
| `os.Root` 目录约束 | Go 标准库（`os`） | `find`、`read_file`、`edit_file` 与工作区写入的目录沙箱；符号链接越界由运行时拒绝，而不是手写路径检查。 |
| 进程执行 | Go 标准库（`os/exec`） | 启动 POSIX Shell 与 argv 二进制、进程组管理、Ctrl-C 投递。 |
| Git | 宿主机原生 `git` | 变更审查基线、按 scope 隔离的 `refs/amg/review/*` 与 worktree 流程——调真实二进制，不重写。 |
| 文件搜索与遍历 | [`ripgrep`](https://github.com/BurntSushi/ripgrep)（`rg`），必需的宿主机二进制 | `search`、`find(mode=glob)`、`find(mode=tree)`：直接用 ripgrep 自带的并行遍历、正则引擎、`.gitignore` 处理、glob 匹配与二进制文件判定。AMG 只在每次调用前做 `os.OpenRoot` 越界校验（绝不传 `--follow`）并限定输出上限。没有回退引擎：缺 `rg` 时服务拒绝启动。 |
| 结构化日志 | Go 标准库（`log/slog`） | stderr 上每行一个 JSON 对象（journald 采集），MCP SDK 自带的 logger 也以 WARN 及以上并入同一输出。 |

**动态消费的公版。** 两项集成在运行时被发现，不随包内置：**Skills Manager** 通过 `skills_root` 目录契约接入，**AgentGateway** 托管的 MCP 路由通过 `shared_mcp_bin` stdio 适配器契约接入。AMG 既不复制这两份目录，也不维护它们的索引。

**版本真源只有 `go.mod`。** 本表有意只列模块与职责、不抄版本号，避免文档与依赖图漂移。每次发版前维护者执行 `go list -m -u`，把每个直接模块追到最新稳定版，并把冻结时点的完整版本快照登记在变更日志与发行说明里；当前快照见[最新发行说明](https://github.com/bsbofmusic/agent-mcp-go/releases/latest)。当公版模块足以承担某项能力时，AMG 选择跟进升级，而不是长出一个本地 fork。

## 满血工具矩阵（12 个工具）

运行中的服务自报版本：`brief(sections=config)` 的第一行是 `version=<版本>`，`/healthz` 响应带 `X-AMG-Version` 头；实时工具面以 `tools/list` 为准。

| 工具 | 覆盖 | 核心特性 |
| --- | --- | --- |
| `shell` | 执行、stdin、停止、argv | POSIX Shell 执行、可调等待窗口、后台长任务续接、Ctrl-C 与进程组终止、无 Shell 解析的直连二进制执行 |
| `read_file` | 文本、图片 | 带行号的窗口读取与原生 MCP 图片块，按扩展名判定；文本扩展名下的二进制内容直接报错 |
| `edit_file` | 整写、补丁 | 原子整体写、带回滚的多文件手术级补丁、`dry_run` 预检 |
| `find` | 列目录、树、glob | `os.OpenRoot` 越界防护；tree 与 glob 跑在 ripgrep 上（遵循 `.gitignore`、跳过生成/依赖目录），list 为原样单层目录 |
| `search` | grep | 基于 ripgrep 的正则检索（Rust 语法），支持 include、忽略大小写、上下文行、自动跳过二进制与有界结果 |
| `show_changes` | 变更审查 | 按仓库串行化基线、按 `scope` 隔离 `refs/amg/review/*`、有界快照超时、MCP Review UI 资源 |
| `skills` | 列表、读取 | stat 快路径缓存、按需读取附属文档、`limit`/`compact` |
| `mcp` | sources、tools、schema、call | 实时发现上游 MCP 模块并原样透传，无第二注册表 |
| `brief` | 简报、环境、规则、存档、配置、笔记、时间 | 唯一只读状态入口，分段渲染，全量目录只在要时才付 |
| `task_state` | 计划、笔记 | 按 `scope` 串行化的任务暂存，匿名会话 30 天自动清理 |
| `file_transfer` | 准备、导出、导入 | 限时单用途 HTTP 上传/下载，`max_file_bytes`（默认 300 MiB）、16 MiB PATCH 分片、服务端 SHA-256、默认防覆盖（需显式 `overwrite=true`）；`import` 只拉取文件对象的公网 HTTPS 地址（拒绝私网、回环、链路本地与保留地址）或 `staged:<name>` 文件 |
| `settings` | 热调参 | 全部可调限额加 `reset`，用 `brief(sections=config)` 回读 |

这 12 个工具各自直接注册、各有独立 handler，不存在投影层，也不存在旧名别名面。`exec_command`、`apply_patch`、`get_agent_brief` 等旧名已物理删除，能力分别并入上表中的对应工具。回滚一版发布的做法是部署上一个二进制或上一个 Nix 代际，而不是切运行时开关。

## 仓内通用 Agent Skill

仓库自带一份与部署无关的 Agent Skill：[`skills/agent-mcp-go/SKILL.md`](skills/agent-mcp-go/SKILL.md)。它教模型先发现实时目录，再用合并后的 action/mode 工具，并讲清动态传参（`brief` 的 sections、`skills` 分页、`edit_file` 的 dry_run、`settings` 热调）、无状态 `scope` 接力和大文件分片传输。它不写死工具数量，也不含任何本机信息，可直接用于任意 AMG 部署：

```sh
cp -r skills/agent-mcp-go ~/.skills-manager/skills/   # 或客户端扫描的任意目录
```

更细的参数组合见 [`skills/agent-mcp-go/references/tool-recipes.md`](skills/agent-mcp-go/references/tool-recipes.md)。

## 开放扩展与推荐生态

AMG 核心完全独立运行。当你需要共享 Skill 库、外部 MCP 服务或跨会话长期记忆时，按以下开放契约接入任意兼容实现即可：

| 能力 | 开放接入契约 | 推荐方案（仅作示例） |
| --- | --- | --- |
| **Skills** | [`skills_root`](docs/integrations.md#local-skills)：存放 `SKILL.md` 技能包的本地目录 | Skills Manager |
| **外部 MCP 工具** | [`shared_mcp_bin`](docs/integrations.md#shared-mcp-cli-contract)：兼容的 stdio 路由适配器可执行文件 | [AgentGateway](https://github.com/agentgateway/agentgateway) + 兼容适配器 |
| **持久化记忆** | [本地磁盘归档](docs/integrations.md#task-continuity-and-memory)：位于 `work_root` 内的 Markdown 与会话归档 | [Obsidian](https://obsidian.md/) + [AgentsView](https://github.com/kenn-io/agentsview) |

AMG 不负责安装、捆绑或托管这些外部组件。将 `skills_root` 或 `shared_mcp_bin` 留空，即可保持单二进制纯净运行。

## 快速开始

**环境要求：** Linux amd64、`curl`、GNU `sha256sum`、`tar` 和 Python 3（服务器需具备 POSIX Shell 与 `git`）。请使用专用非 root 系统账户运行 AMG；持有有效令牌即代表拥有该系统账户的执行权限（详见[安全模型](docs/security.md)）。

### 1. 下载并校验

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

### 2. 生成个人配置

发行包中的 [config.example.json](config.example.json) 使用 `/home/amg` 占位路径。以下脚本会自动替换为当前用户的真实绝对路径，创建 `0700` 权限的工作空间、状态与 Skills 目录，并生成 `0600` 权限的随机 Owner Token（若配置或令牌已存在则拒绝覆盖）：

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

AMG 在 JSON 配置中只接受字面绝对路径，不会自动展开 `~` 或 `$HOME`。

### 3. 启动并检查健康状态

```sh
"$HOME/.local/bin/agent-mcp-go" --config "$HOME/.config/agent-mcp-go/config.json"
```

在另一个终端验证：

```sh
curl -fsS http://127.0.0.1:3100/healthz
```

如需作为后台服务长期运行并启用 cgroup 内存护栏（`MemoryHigh=400M`、`MemoryMax=800M`、`MemorySwapMax=512M`），参考 [systemd/agent-mcp-go.service.example](systemd/agent-mcp-go.service.example)。

### 4. 连接客户端

**静态 Bearer 请求头（适用于 CLI、桌面端或本地客户端）：**

| 配置项 | 填写值 |
| --- | --- |
| **URL** | `http://127.0.0.1:3100/mcp`（若客户端不保留 `Mcp-Session-Id`，改用 `/mcp/stateless`） |
| **Header** | `Authorization: Bearer <mcp-token 文件内容>` |

**托管网页端 OAuth 2.1 授权（适用于 Google Gemini 网页版、Claude 网页版、ChatGPT）：**

1. 通过 HTTPS 反向代理或隧道将 `127.0.0.1:3100` 暴露到公网，在 `config.json` 中将 `public_url` 设为对应的 HTTPS 源站地址，把客户端源站加入 `allowed_origins`，并设置 `"oauth": { "enabled": true }`。
2. 在客户端的自定义 MCP 连接器中填入 `<public_url>/mcp/stateless`（Gemini 网页版强烈推荐）或 `<public_url>/mcp`，`客户端 ID` 与 `客户端密钥` 留空即可自动走零配置动态注册（DCR）。
3. 在弹出的授权确认页输入 `mcp-token` 文件内容完成放行。Access Token 与 Refresh Token 服务端默认永不过期；`/oauth/revoke`（或停服后替换 `<state_dir>/oauth/state.json`）仍可立即吊销。如需限时，将 `access_token_ttl_seconds` / `refresh_token_ttl_days` 设为正数。

**Gemini 网页版接入关键注意事项（实测避坑清单）：**

- **优先填写 `/mcp/stateless`，不要填 `/mcp`：** Gemini 网页版在多轮对话或新开对话之间会重连，且不会稳定保留 `Mcp-Session-Id`，容易导致后续轮次静默丢失工具绑定。改用 `<public_url>/mcp/stateless` 可彻底消除会话状态漂移，同时完整保留 OAuth 2.1、`trusted` 免确认模式以及 46 位浮点安全的后台 Shell 续接句柄。
- **务必使用独立子域名（如 `https://amg.<你的域名>`），不要挂在子路径下：** OAuth 2.1 自动发现端点（`/.well-known/*`）与授权端点（`/oauth/*`）必须位于源站根路径（`/`）。挂在子路径（如 `/amg`）下会破坏标准 RFC 9728/8414 发现与浏览器 `Origin` 校验；独立子域名还能将 TLS 证书、CORS 策略和超时配置与其他站点彻底隔离。
- **反向代理与 CDN 配置：** 为子域名配置可信公网 TLS，关闭响应缓冲（response buffering），将代理读取超时调高至 600s–900s 以适配长命令与大文件传输，并原样透传 `Host`、`Authorization`、`Accept`、`Origin`、`Sec-Fetch-Site` 与 `Mcp-Session-Id` 请求头。若使用 Cloudflare，建议开启纯 DNS 灰云直连，或确保 WAF / 机器人防护不会拦截 `/.well-known/*`、`/oauth/register` 与 `/mcp/stateless`。
- **授权密码、`trusted` 模式与显式 `scope`：** 确保浏览器未拦截 `gemini.google.com` 的授权弹窗；在 AMG 授权确认页输入本机 `mcp-token` 文件内容（纯 `<token>` 或 `Bearer <token>` 均可），而不是 Google 账号密码。私有单人部署建议在 `config.json` 中启用 `"annotations_mode": "trusted"`，免去每次工具调用的重复确认弹窗。在 Gemini 对话中使用时，需从 `@` 弹出菜单点选应用胶囊标签（纯手打文字无效）；在无状态模式下跨轮共享 `task_state`（计划与笔记）或 `show_changes` 状态时，显式传入同一个 `scope` 参数即可。
- **大文件互传（`file_transfer action=prepare`，最高支持 300 MiB+）：** Gemini 网页版不会向 `file_transfer action=import` 透传 ChatGPT 风格的附件下载对象，也不会自动将 `file_transfer action=export` 返回的 MCP 文件资源渲染为对话附件。如需让 Gemini 自动在沙盒与宿主机之间互传文件，请在 Gemini 设置中开启“远程计算机的网络访问”，使沙盒能够直接向 `file_transfer` 生成的临时传输链接发起上传（`PUT`/`PATCH`）和下载（`GET`）。

详细配置与常见客户端授权说明见 [Gemini Web 与 OAuth 客户端](docs/integrations.md#gemini-web-and-oauth-clients) 以及[重复工具确认排障说明](docs/integrations.md#gemini-repeated-tool-confirmations)。

## 多 Agent 并发协作

- **按 `scope` 隔离任务状态：** 为每个并发 Agent 传入独立的 `scope` 字符串，即可隔离各自的 `task_state`（计划与笔记）与 `show_changes` 状态；未指定 `scope` 的匿名会话状态保留 30 天后自动清理。
- **并行修改同一仓库：** 为每个同时改代码的 Agent 分配独立的 `git worktree` 目录，并在 `shell` 调用中通过 `workdir` 传入该路径。
- **单写入者原则：** 后台共享服务启停与 `settings` 参数调整保持由单一协调者执行。

## 从源码构建与测试

需要 **Go 1.26+**：

```sh
CGO_ENABLED=0 go test -count=1 ./...
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go build -buildvcs=false -trimpath -o agent-mcp-go .
```

需要真实配置环境的集成测试默认关闭，可通过设置 `AGENT_MCP_GO_CONFIG` 指向临时测试工作区启用（详见 [最新发行说明](https://github.com/bsbofmusic/agent-mcp-go/releases/latest)）。

## 文档导航

- [配置参考](docs/configuration.md)：全部配置字段、OAuth 2.1 参数、资源上限与 systemd 单元示例。
- [客户端与生态接入](docs/integrations.md)：Gemini 网页版、Claude 网页版、ChatGPT、本地 Skills、共享 MCP CLI 契约与任务连续性。
- [安全模型](docs/security.md)：系统账户隔离、令牌管理、临时传输链接与并发限制。
- [变更日志](CHANGELOG.md) 与 [最新发行说明](https://github.com/bsbofmusic/agent-mcp-go/releases/latest)。

## 许可证与致谢

本项目基于 [MIT 许可证](LICENSE) 开源。工作空间工具语义与文档结构参考了 [Codex Free](https://github.com/hypnguyen1209/codex-free)。内置代码审查界面改编自 Codex Free v1.9.1（MIT 许可，版权所有 © 2026 hypnguyen1209），并包含 [Prism](https://prismjs.com/)（MIT 许可，版权所有 © 2012 Lea Verou），相关声明保留在 [assets/CODEXFREE-REVIEW-LICENSE.txt](assets/CODEXFREE-REVIEW-LICENSE.txt)。
