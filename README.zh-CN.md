# AMG · Agent MCP Go

[English](README.md) | **简体中文**

**让 AI Agent 通过标准 MCP 使用一台完整的工作主机。** 单个 Go 二进制即可在 Linux、macOS 或 Windows 上提供带鉴权的文件操作、交互式 Shell、Git 协作、分块文件传输和动态 Skill/MCP 调用。

**公版标准 · 统综调度 · 满血执行**

![AMG 架构：兼容 MCP 的 Agent 接入独立执行核心，通过开放契约按需挂载 Skills、外部 MCP 路由与工作区记忆](assets/amg-open-architecture.svg)

[快速开始](#快速开始) · [核心架构](#核心理念公版统综满血) · [10 个工具](#满血工具矩阵10-个工具) · [开放生态](#开放扩展与推荐生态) · [配置说明](docs/configuration.md) · [安全模型](docs/security.md) · [最新发行说明](https://github.com/bsbofmusic/agent-mcp-go/releases/latest)

> 本页为英文 [README](README.md) 的简体中文版。配置字段与协议细节以对应原始文档为准；修改英文 README 时同步更新本页。

## 核心理念：公版 · 统综 · 满血

大多数远程 Agent 方案要么用脆弱的胶水脚本硬套自定义协议，要么为改几个文件就强迫部署一整套重型微服务栈。AMG 走的是另一条路：

1. **公版底座，零重复造轮子**
   - 直接基于官方 Go MCP SDK（`github.com/modelcontextprotocol/go-sdk`）、标准 Streamable HTTP 传输协议（有状态 `/mcp` 与无状态 `/mcp/stateless`）以及标准 OAuth 2.1 + PKCE（`S256`）+ RFC 7591 动态客户端注册（DCR）+ RFC 9728/8414 自动发现构建，不魔改协议。
   - 以 `CGO_ENABLED=0` 编译为单个 Go 二进制，命令执行直接调用系统 Shell 和原生 `git`、`rg`（ripgrep）。
   - 对外只暴露干净的文件与 HTTP 开放契约（`skills_root`、`agentgateway_admin_url`、磁盘归档），不捆绑外部组件。单二进制即可独立运行，也能随时接入你现有的工具链。

2. **统综调度，单一真源不分裂**
   - **一个工作空间，多端通用：** 同时兼容 ChatGPT、Gemini 网页版、Claude、豆包工作（Doubao Work）、Qoder 以及各类支持 Streamable HTTP 的桌面端或 CLI Agent，不绑定任何模型厂商。
   - **单一真源，动态按需加载：** AMG 绝不镜像外部目录，也不养后台同步守护进程。握手初始化（`initialize`）时只下发有界紧凑的 Skills 索引（由 `skill_index_entry_bytes` 与 `skill_index_max_bytes` 控制预算）以及工作区 `AGENTS.md`、可选 `bootstrap_files`；只有模型真正需要时才通过 `skills` 按需读取 Skill 全文，或通过 `mcp` 实时查询外部 MCP 路由与 Schema。Skill 正文或上游路由一改，下一次调用立刻生效，无需重启服务。
   - **多 Agent 并发协作：** 支持多个 Agent 并发连接同一台 AMG 实例；配合 `git worktree` 可让多个并发 Agent 在同一仓库并行改代码而不互相覆盖，并发 Shell 调用彼此独立，不再互相排队等待。

3. **满血执行，生产级稳态加固**
   - **开箱即用 10 个工具（直接注册）：** `shell`、`read_file`、`edit_file`、`find`、`search`、`skills`、`mcp`、`brief`、`file_transfer`、`settings`。每个工具只有一个 `action`/`mode` 判别器加扁平参数，模型选动词而不是在几十个近义名字里猜。后台 Shell 会话（46 位浮点安全句柄）、`os.Root` 沙箱内的原子整写与唯一字面精准替换、300 MiB 分块传输（16 MiB PATCH 分片、滑动空闲超时与逐块自动续期、服务端 SHA-256、默认防覆盖），全部收在这 10 个名字之下。
   - **网页端零门槛丝滑授权：** 内置 OAuth 2.1 授权服务器，Access Token 与 Refresh Token 服务端默认均不设有效期（两个 TTL 默认均为 `0`，仍保留正数作为可选限时旋钮），Refresh Token 不轮换，并在响应中附带一年期 `expires_in` 兼容提示值以避免客户端自行脑补短 TTL，完整支持浏览器 CORS 预检，并提供 `annotations_mode` 切换（标准风险语义 `default` 与私有单人部署免频繁弹窗的 `trusted` 模式）。Gemini 网页版等托管客户端无需预先填写 Client ID/Secret 即可零配置动态注册并流畅执行。
   - **高负载下保持有界：** 内置文件操作使用 `os.OpenRoot`。Linux 用描述符绑定搜索目录，并使用已解除目录链接的 ripgrep 过滤文件。并发 Shell 各自等待，运行时限额通过 `settings` 热更新。

## 公版模块与原生能力登记表

AMG 建立在公版轮子之上，不重复造轮子。下表每一行要么是 AMG 直接链接的公版 Go 模块，要么是直接调用的原生能力；这里没有自研协议、自研帧格式，也没有替代调度器。

| 能力 | 公版来源 | AMG 用它做什么 |
| --- | --- | --- |
| MCP 协议、传输、鉴权中间件 | [`modelcontextprotocol/go-sdk`](https://github.com/modelcontextprotocol/go-sdk) | Server、Streamable HTTP（有状态 `/mcp` 与无状态 `/mcp/stateless`）、`auth.RequireBearerToken`、`oauthex` 发现与资源元数据类型。AMG 只补 handler 与策略，绝不另写一套协议实现。 |
| 工具契约的 JSON Schema | [`google/jsonschema-go`](https://github.com/google/jsonschema-go) | 从 Go 结构体推导每个工具的入参与出参 schema，并在测试中校验对外公布的契约。 |
| YAML 解析 | [`yaml/go-yaml`](https://github.com/yaml/go-yaml)（`go.yaml.in/yaml/v3`，YAML 官方组织维护的 Drop-in 延续版，接替已归档的 `go-yaml/yaml`） | 读取 `SKILL.md` frontmatter，构建规范 Skills 索引。 |
| 令牌桶限流 | [`golang.org/x/time/rate`](https://pkg.go.dev/golang.org/x/time/rate) | 约束 OAuth 注册、同意票据与口令尝试频率。 |
| Windows 系统调用 | [`golang.org/x/sys/windows`](https://pkg.go.dev/golang.org/x/sys/windows) | Job Object、文件锁、stdin 管道和令牌 ACL 校验。 |

**原生系统能力。** AMG 刻意直接消费平台能力，而不是再包一层：

| 能力 | 提供方 | 用途 |
| --- | --- | --- |
| `os.Root` 目录约束 | Go 标准库（`os`） | `find`、`read_file`、`edit_file`、`skills` 与工作区写入的目录沙箱；符号链接越界由运行时拒绝，而不是手写路径检查。 |
| 进程执行 | Go 标准库（`os/exec`） | 启动系统 Shell 或直连二进制，并管理进程树终止。 |
| Git | 宿主机原生 `git` | 直接经由 `shell` 执行状态查询、diff、提交与 `git worktree` 流程——绝不重写或另造封装层。 |
| 文件搜索与遍历 | [`ripgrep`](https://github.com/BurntSushi/ripgrep)（`rg`），必需的宿主机二进制 | `search`、`find(mode=glob)` 和 `find(mode=tree)` 使用 ripgrep 的遍历、正则、`.gitignore`、glob 和二进制检测。AMG 校验目标、限制输出，启动 ripgrep 时不传 `--follow`。 |
| 结构化日志 | Go 标准库（`log/slog`） | stderr 上每行一个 JSON 对象（journald 采集），MCP SDK 自带的 logger 也以 WARN 及以上并入同一输出。 |

**动态消费的公版。** 两项集成在运行时被发现，不随包内置：**Skills Manager** 通过 `skills_root` 目录契约接入，**AgentGateway** 托管的 MCP 路由通过原生 Admin API（`agentgateway_admin_url`）直连接入。AMG 既不复制这两份目录，也不维护它们的索引。

**版本真源只有 `go.mod`。** 本表有意只列模块与职责、不抄版本号，避免文档与依赖图漂移。每次发版前维护者执行 `go list -m -u`，把每个直接模块追到最新稳定版，并把冻结时点的完整版本快照登记在变更日志与发行说明里；当前快照见[最新发行说明](https://github.com/bsbofmusic/agent-mcp-go/releases/latest)。当公版模块足以承担某项能力时，AMG 选择跟进升级，而不是长出一个本地 fork。

## 满血工具矩阵（10 个工具）

运行中的服务自报版本：`brief(sections=config)` 的第一行是 `version=<版本>`，`/healthz` 响应带 `X-AMG-Version` 头；实时工具面以 `tools/list` 为准。

| 工具 | 覆盖 | 核心特性 |
| --- | --- | --- |
| `shell` | 执行、stdin、停止、argv | 系统 Shell、可调等待窗口、后台会话续接、终止进程树、直连二进制执行 |
| `read_file` | 文本、图片 | 带行号的窗口读取与原生 MCP 图片块，按扩展名判定；文本扩展名下的二进制内容直接报错 |
| `edit_file` | 整写、替换 | `os.Root` 沙箱内的原子整体写与唯一文本字面精准替换 |
| `find` | 列目录、树、glob | `os.OpenRoot` 越界防护；tree 与 glob 跑在 ripgrep 上（遵循 `.gitignore`、跳过生成/依赖目录），list 为原样单层目录 |
| `search` | grep | ripgrep 正则（Rust 语法）、遵循 ignore 规则的 include 过滤、上下文行、跳过二进制、有界结果 |
| `skills` | 列表、读取 | 缓存 Skills 元数据、在 `os.OpenRoot` 目录约束内按需读附属文档、`limit`/`compact` |
| `mcp` | sources、tools、schema、call | 实时发现上游 MCP 模块并附紧凑 `params` 签名，原生 Streamable HTTP 直连 tools/schema/call 与原样透传，无第二注册表 |
| `brief` | identity、skills、project、bootstrap、config、time | 唯一只读状态入口，分段渲染，全量目录只在要时才付 |
| `file_transfer` | 准备、导出、导入 | 限时单用途 HTTP 上传/下载，`max_file_bytes`（默认 300 MiB）、16 MiB PATCH 分片（滑动空闲超时与逐块续期）、服务端 SHA-256、默认防覆盖（需显式 `overwrite=true`）；`import` 只拉取文件对象的公网 HTTPS 地址（拒绝私网、回环、链路本地与保留地址）或 `staged:<name>` 文件 |
| `settings` | 热调参 | 全部可调限额加 `reset`，用 `brief(sections=config)` 回读 |

这 10 个工具各自直接注册、各有独立 handler，不存在投影层，也不存在旧名别名面。历史工具名（含 v3.0.0 移除的 `show_changes` 与 `task_state`）已物理删除：Git diff/状态直接经 `shell` 运行，持久笔记放工作区或长期记忆归档。回滚一版发布的做法是部署上一个二进制或上一个 Nix 代际，而不是切运行时开关。

## 仓内通用 Agent Skill

仓库自带一份与部署无关的 Agent Skill：[`skills/agent-mcp-go/SKILL.md`](skills/agent-mcp-go/SKILL.md)。它教模型先发现实时目录，再用合并后的 action/mode 工具，并讲清动态传参（`brief` 的 sections、`skills` 分页、`edit_file` 唯一替换、`settings` 热调）与大文件分片传输。它不写死工具数量，也不含任何本机信息，可直接用于任意 AMG 部署：

```sh
cp -r skills/agent-mcp-go ~/.skills-manager/skills/   # 或客户端扫描的任意目录
```

更细的参数组合见 [`skills/agent-mcp-go/references/tool-recipes.md`](skills/agent-mcp-go/references/tool-recipes.md)。

## 开放扩展与推荐生态

AMG 核心完全独立运行。当你需要共享 Skill 库、外部 MCP 服务或跨会话长期记忆时，按以下开放契约接入任意兼容实现即可：

| 能力 | 开放接入契约 | 推荐方案（仅作示例） |
| --- | --- | --- |
| **Skills** | [`skills_root`](docs/integrations.md#local-skills)：存放 `SKILL.md` 技能包的本地目录 | Skills Manager |
| **外部 MCP 工具** | [`agentgateway_admin_url`](docs/integrations.md#agentgateway-native-admin-api-contract)：AgentGateway 原生 Admin API `/config_dump` HTTP 端点 | [AgentGateway](https://github.com/agentgateway/agentgateway) |
| **持久化记忆** | [本地磁盘归档](docs/integrations.md#task-continuity-and-memory)：位于 `work_root` 内的 Markdown 与会话归档 | [Obsidian](https://obsidian.md/) + [AgentsView](https://github.com/kenn-io/agentsview) |

AMG 不负责安装、捆绑或托管这些外部组件。将 `skills_root` 或 `agentgateway_admin_url` 留空，即可保持单二进制纯净运行。

## 平台支持

| 等级 | 架构 | 平台差异 |
| --- | --- | --- |
| **Tier 1 · Linux** | `amd64`、`arm64` | 运行全量 Linux 回归测试。使用 `os.OpenRoot`、`/proc/self/fd` 绑定搜索目录和匿名过滤文件、stat 指纹、POSIX 进程组、`flock` 与防 FIFO 阻塞的 `O_NONBLOCK`。附 Linux systemd 示例。 |
| **Tier 2 · macOS** | `amd64`、`arm64` | 运行原生路径测试。使用 POSIX `sh`/`bash`、进程组、`flock` 与非阻塞打开。Skills 使用 Darwin stat 时间戳。 |
| **Tier 2 · Windows** | `amd64`、`arm64` | 在本地 NTFS 上运行原生路径测试。Shell `exec` 使用 `cmd.exe` 语法，也可用 `argv` 直连二进制。Job Object 管理进程树，stdin 管道支持写入期限，`LockFileEx` 锁住传输台账。Skills 读取有界 frontmatter 来校验缓存。内置文件操作使用 `os.Root` 并检查普通文件类型。 |

macOS 和 Windows 会在启动 ripgrep 前复核目录身份，再按路径切换工作目录。并发本地重命名仍可能发生在复核与切换之间，请使用可信的本地工作区。单文件搜索将已验证的文件交给 ripgrep 的 stdin。include 规则写入服务账户的临时目录，命令返回时删除。强制终止可能留下仅含 include 规则的文件，请使用私有临时目录。

在 Windows 上，`edit_file` 替换和显式覆盖上传要求原普通文件与暂存文件的属主和访问规则一致。若原文件的 ACL 与新文件从父目录继承的 ACL 不同，AMG 会报冲突并保留原文件。

## 快速开始

在服务端安装 `ripgrep` 和 `git`。AMG 启动时检查 `rg`。请用专用非特权账号运行，已鉴权的客户端拥有这个账号的执行权限。[安全模型](docs/security.md)

### 1. 安装

**macOS（Homebrew）**和 **Windows（Scoop）**的命令从 v4.1.0 发布起可用。Homebrew 从版本标签对应的源码构建，Scoop 校验对应架构的 Windows 压缩包。两者都声明 `git` 和 `ripgrep` 依赖。

```sh
brew tap bsbofmusic/agent-mcp-go https://github.com/bsbofmusic/agent-mcp-go && brew install bsbofmusic/agent-mcp-go/agent-mcp-go
```

```powershell
scoop install https://github.com/bsbofmusic/agent-mcp-go/releases/latest/download/agent-mcp-go.json
```

**Linux（tarball）**按 CPU 架构选择并校验归档。之前的发行版已提供 amd64 包，arm64 包从 v4.1.0 开始提供。

```sh
set -eu
case "$(uname -m)" in
  x86_64) arch=amd64 ;;
  aarch64) arch=arm64 ;;
  *) echo 'Unsupported CPU architecture' >&2; exit 1 ;;
esac
# GitHub 会把 /releases/latest 重定向到最新已发布的标签。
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

手动安装 macOS 或 Windows 归档时，选用 `darwin-*.tar.gz` 或 `windows-*.zip`。解压前用 `shasum -a 256` 或 `Get-FileHash -Algorithm SHA256` 对照 `checksums.txt` 中对应条目。[发行页](https://github.com/bsbofmusic/agent-mcp-go/releases/latest)

### 2. 生成个人配置

在 Windows 上，按 PowerShell 示例设置私有 ACL、生成令牌并启动 AMG。[Windows 配置示例](docs/configuration.md#first-run-on-windows)

在 Linux 或 macOS 上，在发行包解压目录执行以下 Python 3 代码。用 Homebrew 安装时，先把 `$(brew --prefix bsbofmusic/agent-mcp-go/agent-mcp-go)/share/agent-mcp-go/config.example.json` 复制到当前目录。脚本创建私有目录和 `0600` 令牌，并保护已有配置免于覆盖。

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

AMG 在 JSON 配置中只接受字面绝对路径，不会自动展开 `~` 或 `$HOME`。

### 3. 启动并检查健康状态

```sh
agent-mcp-go --config "$HOME/.config/agent-mcp-go/config.json"
```

在 Linux 上，先把 `$HOME/.local/bin` 加入 `PATH`，也可用该目录下的二进制绝对路径启动。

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
- **授权密码与 `trusted` 模式：** 确保浏览器未拦截 `gemini.google.com` 的授权弹窗；在 AMG 授权确认页输入本机 `mcp-token` 文件内容（纯 `<token>` 或 `Bearer <token>` 均可），而不是 Google 账号密码。私有单人部署建议在 `config.json` 中启用 `"annotations_mode": "trusted"`，免去每次工具调用的重复确认弹窗。在 Gemini 对话中使用时，需从 `@` 弹出菜单点选应用胶囊标签（纯手打文字无效）。
- **大文件互传（`file_transfer action=prepare`，最高支持 300 MiB+）：** Gemini 网页版不会向 `file_transfer action=import` 透传 ChatGPT 风格的附件下载对象，也不会自动将 `file_transfer action=export` 返回的 MCP 文件资源渲染为对话附件。如需让 Gemini 自动在沙盒与宿主机之间互传文件，请在 Gemini 设置中开启“远程计算机的网络访问”，使沙盒能够直接向 `file_transfer` 生成的临时传输链接发起上传（`PUT`/`PATCH`）和下载（`GET`）。

详细配置与常见客户端授权说明见 [Gemini Web 与 OAuth 客户端](docs/integrations.md#gemini-web-and-oauth-clients) 以及[重复工具确认排障说明](docs/integrations.md#gemini-repeated-tool-confirmations)。

## 多 Agent 并发协作

- **并行修改同一仓库：** 为每个同时改代码的 Agent 分配独立的 `git worktree` 目录，并在 `shell` 调用中通过 `workdir`（或 `brief` 的 `directory`）传入该路径。
- **单写入者原则：** 后台共享服务启停与 `settings` 参数调整保持由单一协调者执行。

## 从源码构建与测试

需要 **Go 1.26+**：

```sh
CGO_ENABLED=0 go test -count=1 ./...
CGO_ENABLED=0 go vet ./...
CGO_ENABLED=0 go build -buildvcs=false -trimpath -o agent-mcp-go .
```

需要真实配置环境的集成测试默认关闭，可通过设置 `AGENT_MCP_GO_CONFIG` 指向临时测试工作区启用（详见 [最新发行说明](https://github.com/bsbofmusic/agent-mcp-go/releases/latest)）。

## 公版退役条件与长期核心

上游实现通过对应验收后，即可删掉这层适配。

| 当前适配 | 退役条件 |
| --- | --- |
| AgentGateway dump 和 `# agw-desc` 解析 | 稳定的运行时 API 能返回当前生效的路由 ID、路径和描述，查询时无需初始化后端。[AgentGateway #4724](https://github.com/agentgateway/agentgateway/issues/4724) |
| `initialize` Skills 摘要和本地 `skills` 发现 | Go SDK 稳定版提供 SEP-2640 和可读取现有 Skill 目录的文件系统 provider。还需在 ChatGPT、Gemini 等目标客户端上实测发现 Skill 和读取附属文件。[Skills 扩展](https://modelcontextprotocol.io/extensions/skills/overview.md)、[SDK 协议](https://github.com/modelcontextprotocol/go-sdk/pull/1238)、[文件系统 provider](https://github.com/modelcontextprotocol/go-sdk/pull/1240) |
| 上游 MCP 渐进发现 | 开源网关或 SDK 稳定支持按需 list/schema/call、原生结果透传与逐路由故障隔离。AgentGateway 的 Enterprise tool modes 尚不满足开源条件。[AgentGateway tool modes](https://docs.solo.io/agentgateway/standalone/latest/mcp/tool-mode/) |
| 内置 OAuth 签发 | 开源网关与 IdP 在真实目标客户端上满足登录、刷新、吊销、受众和身份绑定，并覆盖 CIMD 或客户端仍需的注册兼容。AMG 继续检查 owner bearer 和资源权限。[MCP 客户端注册](https://modelcontextprotocol.io/specification/2026-07-28/basic/authorization/client-registration.md) |
| 非交互 Shell 任务轮询和回执 | Go SDK 与目标客户端稳定支持 MCP Tasks，实测轮询、取消和结果恢复。交互 stdin、进程树和执行限额仍由 AMG 管理。[MCP Tasks 扩展](https://modelcontextprotocol.io/extensions/tasks/overview.md)、[Go SDK #1335](https://github.com/modelcontextprotocol/go-sdk/issues/1335) |
| 断点续传的传输协议 | tus 等标准协议能接入现有客户端流程，同时保留暂存、限额、整件 SHA-256 和默认防覆盖。换传输格式时也要验收这些约束。[tus 断点续传协议](https://tus.io/protocols/resumable-upload) |

AMG 长期承担带鉴权的本机工作区执行。核心包括 `os.OpenRoot` 文件边界、有界的 ripgrep 搜索、命令与进程生命周期、文件安全暂存与中转，以及无需重启的热调参。

## 文档导航

- [配置参考](docs/configuration.md)：全部配置字段、OAuth 2.1 参数、资源上限与 systemd 单元示例。
- [客户端与生态接入](docs/integrations.md)：Gemini 网页版、Claude 网页版、ChatGPT、本地 Skills、共享 MCP CLI 契约与多 worktree 并发协作。
- [安全模型](docs/security.md)：系统账户隔离、令牌管理、临时传输链接与并发限制。
- [变更日志](CHANGELOG.md) 与 [最新发行说明](https://github.com/bsbofmusic/agent-mcp-go/releases/latest)。

## 许可证与致谢

本项目基于 [MIT 许可证](LICENSE) 开源。补丁语法与工作空间工具语义参考了 [Codex Free](https://github.com/hypnguyen1209/codex-free)（MIT 许可，版权所有 © 2026 hypnguyen1209），声明保留在 [NOTICE](NOTICE)。
