# TinyProxyAPI

[![License: MIT](https://img.shields.io/badge/License-MIT-blue.svg)](./LICENSE)
[![Go Report Card](https://goreportcard.com/badge/github.com/gjj2828/TinyProxyAPI)](https://goreportcard.com/report/github.com/gjj2828/TinyProxyAPI)
[![CI](https://github.com/gjj2828/TinyProxyAPI/actions/workflows/ci.yml/badge.svg)](https://github.com/gjj2828/TinyProxyAPI/actions/workflows/ci.yml)
[![Release](https://img.shields.io/github/v/release/gjj2828/TinyProxyAPI)](https://github.com/gjj2828/TinyProxyAPI/releases)

[English](./README_EN.md) | 极轻量的 API 路由代理服务，根据请求中的模型名将请求透传到对应的平台。

## Gemini 原生 API

支持 `POST /v1/models/{model}:{action}` 和 `v1beta`，任意合法操作交由上游判断。按 `[models.gemini]`、`[models]`、默认平台顺序路由；平台别名只改 URL 模型段，正文（包括嵌套模型名）原样发送。`x-goog-api-key` 与查询参数 `key` 两种鉴权方式互斥。

`GET /v1beta/models` 和带 Gemini 凭证的 `GET /v1/models` 返回全部配置模型，支持 `pageSize` 和 `pageToken` 分页；列表不保证模型可用于 Gemini 或受上游支持。手动启用的原始请求日志包含客户端密钥和正文。

```sh
curl -X POST "http://localhost:3178/v1beta/models/fast:generateContent" -H "x-goog-api-key: local-key" -H "Content-Type: application/json" -d '{"contents":[]}'
curl -N -X POST "http://localhost:3178/v1beta/models/fast:streamGenerateContent?alt=sse" -H "x-goog-api-key: local-key" -H "Content-Type: application/json" -d '{"contents":[]}'
```

## 背景

市面上的 API 中转站定价不一：有些提供 `luna` 转发但倍率较高，有些只有 `terra`/`sol`/`astra` 等转发且倍率较低。通过 CPA 代理的请求经常会被中转站识别拦截导致失败。

TinyProxyAPI 的核心优势在于**透传**——除了必须替换的 Header 中的 Host 和 Authorization 之外，Header 中的其他字段和 Body 中的所有内容都原封不动转发，转发行为接近直接请求，因此不会被中转站的风控机制识别。可以将不同平台的中转站聚合起来，通过配置文件按模型名自动路由到合适的中转站。切换中转站只需改 `config.toml`，Codex 客户端侧全程无感知。（唯一例外：平台配置了[模型别名](#上游模型名改写模型别名)时，请求体顶层 `model` 字段会被改写成上游真名，Body 的其余内容仍原封不动。）

## 特性

- **透传** - 使用 `httputil.ReverseProxy`，Body 原封不动转发，仅替换路由必需的 Header（Host 和 Authorization），不做内容检查；唯一的例外是可选的模型名改写（见「上游模型名改写」）
- **多协议** - 支持 `responses`（`/v1/responses`、`/v1/responses/input_tokens`、`/v1/alpha/search`）、`openai`（`/v1/chat/completions`）、`anthropic`（`/v1/messages`、`/v1/messages/count_tokens`）及 `gemini` 原生模型操作端点，请求按原格式透传到上游同名端点
- **灵活路由** - 模型名全量匹配，通过 TOML 配置；可按协议覆盖，让同一模型在不同协议下走不同平台
- **平台抽象** - 同一平台的多个模型共享 base_url 和 api_key
- **模型别名** - 可为平台声明「客户端模型名 → 上游真实模型名」，转发前自动改写请求体的顶层 `model` 字段，客户端可见名不变
- **平台限流** - 可选为平台配置 `rpm`（每分钟请求数）；超额的请求在代理内部排队，不会返回 429
- **热重载** - 改完 `config.toml` 保存即生效（基于 fsnotify 跨平台监听）；Linux 也可发 SIGHUP 触发
- **自动初始化** - 未检测到配置文件时自动生成默认 `config.toml`。Windows 打开编辑器，Linux 提示配置路径后退出
- **系统托盘** - Windows 运行时隐藏控制台窗口，通过托盘图标管理程序（显示/隐藏日志窗口、打开配置文件、退出）
- **日志窗口** - 可查看程序运行日志，支持启动时自动显示
- **请求调试记录** - 托盘菜单可开启，把收到的客户端请求（请求头 + 原始请求体）追加写入独立文件，默认关闭且不记住状态

> **支持的端点**：`/v1/responses`、`/v1/responses/input_tokens`（OpenAI Responses API，Codex 使用）、`/v1/alpha/search`（Codex standalone 联网搜索）、`/v1/chat/completions`（OpenAI Chat Completions API）、`/v1/messages`、`/v1/messages/count_tokens`（Anthropic Messages API），以及 `POST /v1/models/{model}:{action}`、`POST /v1beta/models/{model}:{action}`（Gemini 原生模型操作）。请求按原格式透传到上游同名端点，代理仅替换 Host 与鉴权头（Anthropic 自动使用 `x-api-key`）；若平台配置了模型别名表，旧协议改写请求体顶层 `model`，Gemini 改写 URL 中的模型段。

## 快速开始

直接查看 [Linux 部署](#linux) 或 [Windows 运行说明](#windows)。

### 配置文件

```toml
# config.toml
allowed_keys = ["your-client-key-here"]

[server]
addr = "127.0.0.1:3178"

[default]
platform = "openai"

[platforms]
# 需要限流时，把下面这行示例取消注释并换成你自己的平台（平台名不要和上面的重名）：
# "my-platform" = { base_url = "https://api.openai.com", api_key = "sk-your-key", rpm = 60 }
"openai" = { base_url = "https://api.openai.com", api_key = "sk-your-key" }
"anthropic" = { base_url = "https://api.anthropic.com", api_key = "sk-ant-your-key" }

[models]
# 通用映射：model -> platform，未按协议特别指定时使用
"gpt-4o" = "openai"
"gpt-4o-mini" = "openai"
"claude-sonnet-4-20250514" = "anthropic"

# 可选：按协议覆盖，优先级高于上面的 [models]
# 协议名由客户端端点决定：responses / openai / anthropic / gemini
# [models.responses]
# "gpt-4o" = "anthropic"
```

> **协议说明**：客户端请求的端点决定协议，并按原格式透传到上游同名端点——
> `POST /v1/responses`、`POST /v1/responses/input_tokens`、`POST /v1/alpha/search` → `responses`；`POST /v1/chat/completions` → `openai`；`POST /v1/messages`、`POST /v1/messages/count_tokens` → `anthropic`；`POST /v1/models/{model}:{action}` 和 `POST /v1beta/models/{model}:{action}` → `gemini`。
> 路由按「(协议, 模型) → 平台」匹配：先查 `[models.<协议>]`，再查 `[models]`，最后回退 `[default].platform`。
> 因此同名模型在不同协议下可以指向不同平台。向 Anthropic 上游转发时会自动使用 `x-api-key`（并在缺失时补默认 `anthropic-version`），不会泄露客户端凭证。

> **Codex 内置联网搜索**：`/v1/alpha/search` 是 Codex CLI 新版使用的 standalone 搜索端点，请求体与响应体均原样透传，模型解析沿用 `responses` 段（`[models.responses]` → `[models]` → `[default].platform`）。它要求上游平台本身实现该端点——只支持 `/v1/responses` 的中转站会在这一请求上返回 404，这是上游能力问题，与代理无关。

### 多平台顺序轮询

`[models]` 与 `[models.<协议>]` 的映射值支持两种写法：

```toml
# 字符串 = 单平台（与旧版配置完全一致）
"agnes-3.0-flash" = "agnes"

# 数组 = 按顺序轮询多个平台
"agnes-3.0-flash" = ["agnes", "agnes-01", "agnes-02"]
```

- **严格顺序循环**：请求严格按数组顺序轮询——第 1 个请求走 `agnes`，第 2 个走 `agnes-01`，第 3 个走 `agnes-02`，第 4 个回到 `agnes`，如此循环。每个模型、每个协议、通用映射与专用映射各自独立维护轮询位置，互不影响。
- **失败不重试、不改投**：无论上游返回什么（包括 5xx），代理都不重试、不改投下一个平台——上游响应原样透传给客户端。失败之后，下一个请求仍按正常顺序轮转，不做任何补偿。
- **鉴权失败不推进位置**：本地鉴权失败（401）发生在轮询选择之前，不推进任何位置；鉴权通过后轮询位置照常推进，例如命中一个 `[platforms]` 中不存在的 platform 时本地返回 404，但位置已经推进，下一个请求继续轮转。
- **RPM 在选中的 platform 上排队**：平台限流只作用于本次轮询选中的 platform——额度耗尽时请求在代理内部排队等待，不跳过该平台改投下一个。
- **每个轮询 platform 应代表独立上游账号／配额**：多个 platform ID 指向同一个上游 API Key 时不会共享本地限流桶（每个 ID 各有一份桶），请确保轮询数组里的每个 platform 对应一个独立的账号／配额。
- **失败日志**：所有非 2xx 响应（含上游 4xx/5xx、本地 401/404/400）都会在普通运行日志中记录协议、模型、platform 与状态码；成功请求不记录。该失败日志与「记录请求到文件」功能相互独立，不复制请求正文。RPM 限流器内部错误返回 503；客户端在等待期间取消时不写任何 HTTP 响应。
- **`GET /v1/models` 的 `owned_by`**：多平台模型的 `owned_by` 返回按配置顺序逗号连接的全部候选 platform ID（如 `agnes,agnes-01,agnes-02`）；单平台模型不变。

### 上游模型名改写（模型别名）

同一个客户端模型名打到不同上游时，各上游的真实模型名可能不同。
平台可以声明「客户端模型名 → 上游真实模型名」的别名表，代理在转发前
把请求体顶层的 `model` 字段改写成上游真名——客户端（Codex CLI、SDK 等）
看到的名字保持不变，不用跟着上游改名。

```toml
[platforms.intern-ai]
base_url = "https://discovery-api.intern-ai.org.cn"
api_key = "your-intern-ai-key"

[platforms.intern-ai.model_aliases]
"deepseek-flash" = "deepseek-v4.1-flash-1017"

[models]
"deepseek-flash" = "intern-ai"
```

- **别名表挂在平台下**，只影响路由到该平台的请求。轮询到哪个平台就用哪个平台的别名表。
- **别名查找与路由来源无关**：协议覆盖（`[models.<protocol>]`）、通用映射（`[models]`）、
  默认平台兜底（`[default].platform`）三条路径都吃同一份别名表。
- **未命中不改写**：别名表里没有该模型名、或新旧同名时，请求体原样转发，不报错。
  没配 `model_aliases` 的平台行为与该功能上线前完全一致。
- **配置校验**：别名表里出现空键或空值时，配置加载直接失败并报错，不会静默忽略。
- **只改顶层 `model` 字段**，其余字段逐字节原样保留；原有端点
  （`/v1/responses`、`/v1/responses/input_tokens`、`/v1/alpha/search`、
  `/v1/chat/completions`、`/v1/messages`、`/v1/messages/count_tokens`）统一适用。
- **改写目标与解析规则一致**：代理解析客户端模型名用的是 JSON 的标准规则，
  改写命中的也是同一个键（键名大小写不敏感，重复键取最后一个生效的值）。
- **响应体不改写**：上游返回的 `"model":"deepseek-v4.1-flash-1017"` 原样给客户端。
  `GET /v1/models` 列出的也是客户端可见名，不暴露上游真名。
- **请求日志记的是原始入站 body**（客户端发的名字），改写只发生在出站方向。

> ⚠️ **TOML 坑**：`allowed_keys` 是顶层 key，必须放在**所有 `[table]` 之前**。
> 如果写在 `[default]` 之后，它会被归入 `[default]` 表，但由于 `DefaultConfig` 结构体没有 `AllowedKeys` 字段，这个值会被**静默忽略**，导致所有客户端 key 都被白名单拒绝、代理返回 401 `invalid api key`。

### 平台限流（RPM）

给平台加上可选的 `rpm`（每分钟请求数）后，代理会在本地把超额的请求排队，保证**任意滚动 60 秒窗口内发往上游的请求数不超过 `rpm`**——这正是上游账号配额的判定方式，因此不会触发上游 429。

- **平台级配额**：路由到同一平台的所有模型、所有客户端 api_key 共用这一份配额（它们对应的是上游同一个 api_key）。
- **一直等，不拒绝**：超额的请求在代理内部按先进先出排队，直到窗口腾出空位才发往上游。代理不会因为排队而返回 429。
- **不写 `rpm` 就是不限流**：行为与不加这个配置时完全一样，`rpm = 0` 亦然。
- **只统计真正发往上游的请求**：本地鉴权失败（401）、模型未配置（404）、body 解析失败（400）都不占用配额。
- **客户端断开**：等待期间客户端断开连接的请求会退出队列，不占用配额。
- **热重载**：改完 `config.toml` 保存即生效。调整上限不会清空已用配额，因此**调小**上限（但仍大于 0）不会让请求突然涌向上游。
- ⚠️ **删除 `rpm`（或把它设为 0）会立刻放行该平台全部排队中的请求，并取消该平台的限流**——这恰恰是最容易打爆上游的操作，请谨慎使用。

需要限流时，在平台配置里写上 `rpm` 字段即可启用（见下方示例）；不写则完全不限流：

```toml
[platforms]
# 该平台共享 60 次/分钟的配额，超出的请求在代理内部排队
"openai" = { base_url = "https://api.openai.com", api_key = "sk-your-key", rpm = 60 }
```

> `rpm` 必须是非负整数；写成负数会导致配置加载失败并弹出错误提示。

### 日志窗口与日志文件

托盘菜单里的「显示日志」打开的窗口默认保留**最近 1000 行**日志，超出后自动丢弃最旧的一半，保证窗口不会无限膨胀。

- **可滚动、可跟随**：窗口带垂直滚动条；新日志追加在末尾，视口在底部时自动跟随最新一行。
- **上滚即暂停跟随**：手动往上滚动后，新日志不再抢走视口（可以安安静静看旧日志）；滚回底部即恢复自动跟随。
- **可配置**：行数上限由 `[log].max_lines` 控制，保存 `config.toml` 后**自动生效**（在界面下一次刷新时裁剪窗口）。

日志同时写入磁盘文件，默认路径 `~/.tinyproxyapi/logs/tinyproxyapi.log`，**跨重启保留**。文件按**体积**轮转：默认单个文件最大 1MB，超出即轮转为备份文件（`tinyproxyapi.log.1`、`.2`…），因此**默认配置下**磁盘占用有硬上界（`max_file_mb = 0` 表示不按体积轮转，此时文件只增不减、没有上界）。

| 配置项 | 默认值 | 说明 |
|---|---|---|
| `max_lines` | `1000` | 日志窗口保留的最大**行数**（按**硬行数**计：一条日志本身若含嵌入换行，会占多行）；超限时丢弃最旧的一半。`0` 表示不限制 |
| `log_to_file` | `true` | 是否写入日志文件；设为 `false` 则只写窗口 |
| `max_file_mb` | `1` | 单个日志文件的大小上限（MB），超出即轮转。`0` 表示不按体积轮转 |
| `keep_files` | `3` | 保留的日志文件**总份数（含当前文件）**；默认即当前文件 + 2 份备份 |

```toml
[log]
max_lines = 1000
log_to_file = true
max_file_mb = 1
keep_files = 3
```

- **磁盘占用上界** ≈ `keep_files × max_file_mb`（默认约 3MB）。`keep_files = 3` 表示当前文件加 2 份历史备份，不是 3 份历史。轮转判定是「当前大小 + 本次写入长度 > 上限」，所以当前文件最多比 `max_file_mb` 多出一条日志的体积；`max_file_mb = 0` 时不轮转，没有上界。
- **`keep_files = 0`** 会被配置层归一为 **1**，即只保留当前文件、不留任何备份。
- **负值是配置错误**：`max_lines`、`max_file_mb`、`keep_files` 写成负数会导致配置加载失败并弹出错误提示（与 `rpm` 负数的处理一致）。
- **热重载**：`max_lines` 改动自动生效；`log_to_file = false` 会立刻关闭文件、此后不再写文件；`max_file_mb` 与 `keep_files` 的改动在**下一次轮转时**生效。
- **启动标记**：每次启动都会在**本次运行写入内容的开头**写一行 `===== TinyProxyAPI started 2026-11-05 12:00:00 =====`，便于区分不同次运行。日志文件以追加方式打开且跨重启保留，所以第二次启动的标记行出现在上一轮内容**之后**，而不是整个文件的最开头。
- **降级不中断**：日志文件写失败（如磁盘满、目录无权限）时，程序会**继续尝试**；只有**连续失败 3 次**才降级为「只写窗口」，代理继续正常运行。
- **轮转失败不降级**：轮转（例如备份文件被其它程序占用）失败时，本次日志内容**已经写入当前文件**，文件日志继续工作，只在窗口里给出一条告警。

### 请求调试记录（记录请求到文件）

需要排查「客户端到底发了什么」时，可勾选托盘图标右键菜单里的「记录请求到文件」（位于「日志启动时显示」下方、「退出」上方）。

- **默认关闭，且不记住状态**：程序每次启动都是关闭的；开关状态只存在于进程内，不写入 `state.json`，也没有对应的 `config.toml` 配置项。
- **记录全部入站请求**：TinyProxyAPI 收到的**所有** HTTP 请求都会被记录——包括 `GET /v1/models`、未知路径（404）、鉴权失败（401）、请求体非法（400）与正常转发；不区分是否转发成功。
- **记录内容**：请求方法 / 路径 / HTTP 版本、**全部请求头**、**完整原始请求体**。`Authorization`、Cookie、`x-api-key` 等敏感字段**原样保留、不脱敏**；请求体**不 JSON 格式化、不截断、不设长度上限**，记录的是请求体负载字节。
- **格式边界**：Go 会规范化请求头名称并按字典序输出，无法还原客户端发送的原始大小写与顺序；chunked 的分帧本身不保留，记录的是解码后的负载字节；客户端显式发送 `Content-Length: 0` 与没有发送该头无法区分。
- **文件位置**：`~/.tinyproxyapi/logs/requests.log`（遵循 `TINYPROXYAPI_HOME` 环境变量的既有目录规则）。
- **持续追加**：文件只追加，**不轮转**、不产生备份、不自动清理；程序重启后会继续追加到旧内容之后。
- **关闭即停止**：取消勾选后立即停止记录并释放文件句柄。需要清理旧记录时，先取消勾选，再手动删除 `requests.log`。
- **降级不影响其它请求**：文件打不开或写入失败时，只在日志窗口给出告警，当前请求与代理转发照常进行；文件打不开时菜单会自动回到未勾选状态。请求体读取中断时，已读到的部分字节与错误标记会写进 `requests.log`，日志窗口给出告警，读取错误原样传给下游（**该请求本身可能失败**），但代理进程继续正常服务其它请求。

> ⚠️ **敏感文件**：记录文件包含完整的 API Key、Cookie 与请求内容，属于敏感文件，请勿随手分享，也不要提交到仓库。

### 运行

#### Linux

用 `uname -m` 查看架构，`x86_64` 选 `linux-amd64`，`aarch64` 选 `linux-arm64`。下载后解压并进入目录。二进制无需桌面环境或 Go，访问 HTTPS 上游需要系统 CA 证书。

```bash
# 仅从源码构建时执行（Go 1.26.5+）
CGO_ENABLED=0 go build -trimpath -o TinyProxyAPI .
```

把 Windows 上的 `config.toml` 复制到当前目录。没有现成配置时，先运行一次 `./TinyProxyAPI`，程序会生成模板后退出。请替换示例中的 `allowed_keys` 和上游 `api_key`，配置模型后再启动。

```bash
chmod 600 config.toml
./TinyProxyAPI -config ./config.toml
```

Linux 相对路径按当前工作目录解析。新模板只监听 `127.0.0.1:3178`。旧配置中的 `:3178` 会监听所有网卡，迁移前请检查。如需远程访问，请限制防火墙放行范围并使用 TLS。

在另一个终端验证本地鉴权和模型列表，把示例密钥换成 `allowed_keys` 中的一项。这一步不会请求上游。

```bash
curl -fsS http://127.0.0.1:3178/v1/models -H 'Authorization: Bearer your-client-key'
```

Linux 日志输出到标准错误，按配置同时写入 `~/.tinyproxyapi/logs/tinyproxyapi.log`。托盘、自动打开编辑器和日志窗口仅在 Windows 提供。Linux 调试时可加 `-request-log`，本次进程会把含密钥的完整请求头和正文写入 `requests.log`，默认关闭。Ctrl+C 或 SIGTERM 会等待在途请求完成，最多等 30 秒。

#### 可选的 systemd 用户服务

先停止前台进程，使用运行服务的普通用户执行。升级时保留已有服务配置，更新程序后重启服务。

```bash
install -Dm755 TinyProxyAPI ~/.local/bin/TinyProxyAPI
test -e ~/.config/tinyproxyapi/config.toml || install -Dm600 config.toml ~/.config/tinyproxyapi/config.toml
install -Dm644 deploy/tinyproxyapi.service ~/.config/systemd/user/tinyproxyapi.service
systemctl --user daemon-reload
systemctl --user enable --now tinyproxyapi
systemctl --user status tinyproxyapi
journalctl --user -u tinyproxyapi -f
```

服务读取 `~/.config/tinyproxyapi/config.toml`，保存后自动重载，也可以执行 `systemctl --user reload tinyproxyapi`。用户服务默认登录时启动。若需开机启动且注销后保持运行，可在该用户下执行 `sudo loginctl enable-linger "$USER"`。

#### Windows

```powershell
# Windows 构建（隐藏控制台窗口）
.\build.cmd

# 运行
.\TinyProxyAPI.exe -config config.toml
```

> **请用 `build.cmd`，不要直接跑 `build.ps1`。**
> `build.cmd` 只是给 `build.ps1` 加了一层 `-ExecutionPolicy Bypass` 的包装。
> 如果你的 PowerShell 执行策略是默认的 `RemoteSigned`，而工作区里的 `.ps1`
> 文件带有 Low 完整性标签（部分沙箱环境会给整个目录树打这个标签），PowerShell 会把该文件
> 判定为「非本地」来源并要求数字签名，于是直接 `.\build.ps1` 会报
> `未对文件 build.ps1 进行数字签名`。`build.cmd` 不受 PowerShell 执行策略约束，可以正常加载。

> **构建必须在普通 PowerShell 窗口里跑。** `build.ps1` 结尾会用
> `icacls TinyProxyAPI.exe /setintegritylevel M` 把 exe 的完整性标签重置为 Medium。
> Windows 规定进程实际完整性级别 = min(调用者 IL, 文件 IL)，所以 exe 会继承工作区的
> Low 标签；Low IL 进程受 UIPI 限制，无法向 explorer 通知区域发窗口消息，
> `Shell_NotifyIcon` 必然失败——表现就是启动即报「托盘创建失败」。
> 若在 Low 完整性环境里构建，脚本会给出警告，此时产出的 exe 无法创建托盘图标，
> 需在普通 PowerShell 里重新执行 `icacls TinyProxyAPI.exe /setintegritylevel M` 修复。

> 或手动构建：`go build -ldflags="-H windowsgui" -o TinyProxyAPI.exe .`
> Windows 上 `go build -o name .` 不会自动补 `.exe` 后缀，必须显式指定。
> 手动构建**不会**重置完整性标签，托盘图标可能无法创建。

### 请求示例

**模型列表：**
```bash
curl http://localhost:3178/v1/models
```

**Responses（OpenAI Responses API）：**
```bash
curl -X POST http://localhost:3178/v1/responses \
  -H "Content-Type: application/json" \
  -d '{"model": "gpt-4o", "input": "Hello"}'
```

**Chat Completions（OpenAI Chat Completions API）：**
```bash
curl -X POST http://localhost:3178/v1/chat/completions \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer your-client-key" \
  -d '{"model": "gpt-4o", "messages": [{"role": "user", "content": "Hello"}]}'
```

**Messages（Anthropic Messages API）：**
```bash
curl -X POST http://localhost:3178/v1/messages \
  -H "Content-Type: application/json" \
  -H "x-api-key: your-client-key" \
  -d '{"model": "claude-sonnet-4-20250514", "max_tokens": 1024, "messages": [{"role": "user", "content": "Hello"}]}'
```

**Token 计数（Anthropic Messages API）：**
```bash
curl -X POST http://localhost:3178/v1/messages/count_tokens \
  -H "Content-Type: application/json" \
  -H "x-api-key: your-client-key" \
  -d '{"model": "claude-sonnet-4-20250514", "messages": [{"role": "user", "content": "Hello"}]}'
```

**Token 计数（OpenAI Responses API）：**
```bash
curl -X POST http://localhost:3178/v1/responses/input_tokens \
  -H "Content-Type: application/json" \
  -H "Authorization: Bearer your-client-key" \
  -d '{"model": "gpt-4o", "input": "Hello"}'
```

## 配置热重载

**保存 `config.toml` 后自动生效**——程序通过 fsnotify 监听配置文件，跨平台都支持（Windows / Linux）。

Linux 上可将 `PID` 设为目标进程号后手动触发。修改监听地址需要重启。

```bash
kill -HUP "$PID"
```

## 系统托盘（Windows）

程序启动后会在系统托盘显示图标，右键菜单提供以下功能：

| 菜单项 | 功能 |
|--------|------|
| 显示日志 | 勾选后显示日志查看窗口 |
| 日志启动时显示 | 勾选后下次启动自动显示日志窗口 |
| 记录请求到文件 | 勾选后把收到的客户端请求追加写入 `requests.log`（默认关闭，不记住状态） |
| 开机自启动 | 勾选后下次开机登录自动运行（状态存于 Windows 注册表，默认关闭） |
| 打开配置文件 | 使用系统关联程序（或记事本兜底）打开配置文件 |
| 退出 | 关闭程序 |

- 单击托盘图标可切换日志窗口显示状态（替代了旧版的双击）
- 点击最小化按钮会隐藏窗口到托盘

> **启动时报「创建托盘图标失败」？** 先运行 `icacls TinyProxyAPI.exe`，
> 若输出里有 `Mandatory Label\Low Mandatory Level`，说明 exe 继承了工作区的低完整性标签，
> 在普通 PowerShell 里执行 `icacls TinyProxyAPI.exe /setintegritylevel M` 修复即可。
> 根因与原理见 [build.ps1](./build.ps1) 内的注释。

### 界面截图

右键单击系统托盘图标，可以显示日志、设置是否在启动时自动显示日志，或退出程序：

![TinyProxyAPI 托盘菜单](./docs/screenshots/tray-menu.png)

日志窗口会显示服务器启动、配置热重载以及运行时错误等信息：

![TinyProxyAPI 日志窗口](./docs/screenshots/log-window.png)

### 界面状态

「日志启动时显示」的设置**不由 `config.toml` 管理**，而是由托盘菜单控制，保存在用户目录的 `~/.tinyproxyapi/state.json` 中，默认值为启动时显示。

`config.toml` 始终只读——程序不会写回该文件，你的注释和格式不会被改动。

### 开机自启动

勾选托盘菜单里的「开机自启动」后，程序会在 Windows 的当前用户启动项里
注册自己，下次开机登录即自动在后台运行，不必再手工双击 exe。

- 开关状态只保存在注册表里，程序**不写** `config.toml`。
- 注册表位置：`HKEY_CURRENT_USER\Software\Microsoft\Windows\CurrentVersion\Run`，
  值名 `TinyProxyAPI`，内容是带双引号的 exe 绝对路径。
- 用 `HKEY_CURRENT_USER`（而不是 `HKLM`）不需要管理员权限，改动只影响当前用户；
  在任务管理器的「启动」标签页里可以随时看到并手动禁用。
- 取消勾选即删除该值。
- 若你用 `-config` 指定了 exe 目录以外的配置文件，启动项里会带上
  `--config "<配置文件路径>"`，开机后加载的仍是同一份配置。
- exe 被挪走或改名后，启动项会在下次运行时自动修正回当前路径。
- 若启动项指向的另一个 exe 仍然存在（例如你手动改过），程序不会擅自改写它，
  只在日志窗口里提示一行。
- 开机自动运行时若 `config.toml` 缺失，仍按既有行为提示并打开配置文件。

### 端口被占用

程序启动时会先占用配置里的监听端口。若该端口已被占用（通常是主实例还在跑），
程序会弹窗（标题「启动失败」）提示「端口 :3178 已被占用，程序可能已经在运行」并
退出，**不会**留下托盘图标——避免出现「图标在、其实没在监听」的假运行状态。

### 重新生成图标

托盘图标由 `tools/genicon` 生成并嵌入 `rsrc_windows_amd64.syso`，单文件分发即可，无需准备外部图标文件：

```bash
go run ./tools/genicon
rsrc -manifest TinyProxyAPI.exe.manifest -ico icon.ico -o rsrc_windows_amd64.syso
```

生成产物 `icon.ico` 与 `rsrc_windows_amd64.syso` 需要一并提交。

> **注意**：`rsrc` 分配的 GROUP_ICON 资源 ID 取决于 ICO 内的图像条目数，不是固定值。改动 `tools/genicon/` 后如果条目数变化，必须更新 `tray/tray.go` 里的 `iconResourceID` 常量——构建 exe 后用 `go run ./tools/resid TinyProxyAPI.exe` 读出实际 ID 再核对。

## 项目结构

```
TinyProxyAPI/
├── main.go            # 共享代理、热重载和日志
├── main_linux.go      # Linux 命令行入口与退出处理
├── main_windows.go    # Windows 界面与托盘
├── deploy/tinyproxyapi.service # systemd 用户服务
├── main_autostart.go  # 开机自启接线（托盘菜单 ↔ 注册表）
├── main_listen.go     # 监听端口建立（端口被占用时直接失败退出）
├── config/
│   ├── loader.go      # 配置加载（只读，不写回 config.toml）
│   └── template.go    # 默认配置模板与初始化创建
├── state/
│   └── state.go       # 界面状态读写（state.json）
├── handler/
│   ├── proxy.go       # 请求处理与转发
│   ├── failurelog.go  # 失败请求日志（协议 / 模型 / 平台 / 状态码）
│   ├── gemini_path.go # Gemini 端点解析（模型:操作）
│   ├── gemini_auth.go # Gemini 鉴权识别（x-goog-api-key / key 查询参数）
│   └── gemini_models.go # Gemini 模型列表（分页）
├── matcher/
│   └── matcher.go     # 路由匹配
├── routing/
│   └── routing.go     # 多平台顺序轮询注册表（跨热重载保留轮询位置）
├── modelalias/
│   └── modelalias.go  # 请求体顶层 model 字段改写（模型别名）
├── limiter/
│   ├── limiter.go     # 平台级 RPM 限流（滚动窗口 + FIFO 排队）
│   └── registry.go    # 限流器注册表（跨热重载复用同一份配额）
├── requestlog/
│   ├── requestlog.go  # 请求调试记录（写入 requests.log）
│   └── middleware.go  # 请求记录中间件
├── logfile/
│   └── logfile.go     # 日志文件轮转写入
├── signal/
│   ├── sighup.go      # SIGHUP 信号处理（Linux）
│   └── watcher.go     # fsnotify 文件监听（跨平台）
├── autostart/
│   └── autostart.go   # 开机自启（HKCU Run 键读写与命令行拼装）
├── tray/
│   ├── tray.go        # 系统托盘管理
│   ├── logwindow.go   # 日志窗口
│   ├── logledger.go   # 日志窗口的行数计量与截断
│   └── editwin.go     # 日志窗口的 Win32 编辑控件原语
├── tools/
│   ├── genicon/       # 生成 icon.ico
│   └── resid/         # 从 exe 读出图标资源 ID
├── config.toml        # 配置文件（含密钥，不入库）
├── config.toml.example  # 配置模板
├── icon.ico           # 图标资源，已嵌入 rsrc_windows_amd64.syso
├── rsrc_windows_amd64.syso # 内嵌资源（图标 + manifest），构建时自动链接
├── build.cmd          # Windows 构建入口（推荐使用）
├── build.ps1          # Windows 构建脚本（由 build.cmd 调用）
└── TinyProxyAPI.exe.manifest # 公共控件 manifest
```

## 依赖

- Go 1.26.5+
- github.com/pelletier/go-toml/v2
- github.com/fsnotify/fsnotify
- github.com/lxn/walk（系统托盘）
- github.com/lxn/win（Win32 控件原语）
- golang.org/x/sys（系统调用）

## 开源协议

本项目基于 [MIT License](./LICENSE) 开源。
