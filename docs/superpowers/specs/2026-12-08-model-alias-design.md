# 上游模型名改写（模型别名）设计

日期：2026-12-08
状态：已确认，待实现

## 背景

TinyProxyAPI 当前的模型配置只做**路由**，不做**改名**：

- `[models]` / `[models.<protocol>]` 把「客户端请求的模型名」映射到「平台候选列表」。
- 请求体里的 `model` 字段是**原样转发**给上游的：`handler/proxy.go` 读出 body 后原样恢复，
  Director 只改写 Host 与鉴权头，不触碰 body。

于是同一个客户端模型名打到不同上游时，上游收到的永远是客户端写的那个名字。
如果上游只认另一个名字（例如客户端写 `deepseek-flash`，上游只认 `deepseek-v4.1-flash-1017`），
请求就会因模型名不被上游接受而失败。

本设计新增一层**上游模型名改写**：转发前把请求体顶层 `model` 字段替换成该平台声明的上游真实模型名。

## 目标

- 客户端侧模型名保持稳定（客户端配置、SDK、Codex CLI 都不用改）。
- 同一客户端模型名路由到不同平台时，各平台可用各自的上游真名。
- 现有配置零改动即行为不变。

## 非目标（YAGNI）

- **不改写响应体**：上游返回的 `"model":"deepseek-v4.1-flash-1017"` 原样给客户端。
  流式响应逐块改写风险高、收益低，第一版不做。
- **不按协议分层别名**：先做平台级单层。真出现同一平台跨协议不同真名，再扩展。
- **不改失败日志格式**：`model=` 仍记客户端侧别名，不改成 `client->upstream`。
- **不在 `GET /v1/models` 暴露上游真名**：列出的仍是 `[models]` 的键（客户端可见名）。

## 配置

### 语法

平台新增 `model_aliases` 字段：别名键 = 客户端可见名，别名值 = 上游真实模型名。

推荐子表风格（可读，别名多了不会变成一行巨物）：

```toml
[platforms.intern-ai]
base_url = "https://discovery-api.intern-ai.org.cn"
api_key = "xxx"
rpm = 3

[platforms.intern-ai.model_aliases]
"deepseek-flash" = "deepseek-v4.1-flash-1017"

[models]
"deepseek-flash" = "intern-ai"
```

也支持单行 inline table（与项目现有 `config.toml.example` 风格一致）：

```toml
[platforms]
"intern-ai" = { base_url = "https://discovery-api.intern-ai.org.cn", api_key = "xxx", rpm = 3, model_aliases = { "deepseek-flash" = "deepseek-v4.1-flash-1017" } }
```

**注意**：多行 inline table（inline table 跨行）不符合 TOML 1.0 规范，
虽然 go-toml v2 能容忍，但文档与示例中不采用。

### 配置校验

- 别名键与别名值都不得为空字符串，否则 `LoadConfig` 报错（与现有「platform id 不得为空」的处理一致）。
- 别名指向的上游模型名不做存在性校验——代理无法知道上游有哪些模型。

### 与现有配置语法的关系

`model_aliases` 挂在 `[platforms]` 下，**不进 `[models]`**。
`config/loader.go` 目前把 `[models]` 下任何 map 值的条目当作「协议子表」，
把别名写成 `[models]` 里的表结构会与该判定冲突。平台级方案天然避开这个冲突，
`config/loader.go` 的 `[models]` 解析逻辑不需要改动。

## 数据流

改写点位于**平台解析之后、转发之前**：

1. 读 body（现有 `handler/proxy.go` 读 body 逻辑）
2. 解析顶层 `model` → 路由（`matcher.Match`）→ 鉴权 → 轮询选出平台 → 取平台配置
3. 查该平台的 `model_aliases[客户端模型名]`
   - 未命中，或命中的值与原值相同 → 不改写，继续
   - 命中且值不同 → 改写 body 顶层 `model` 值
4. 把改写后的 body 挂回 `r.Body`，同步修正 `r.ContentLength` 与 `Content-Length` 头
5. 转发

关键性质：**别名查找与路由来源无关**。
协议覆盖（`[models.responses]`）、通用映射（`[models]`）、默认平台兜底（`[default].platform`）
三条路径都吃同一份平台别名表。

这是平台级方案相对「`[models]` 里写 `platform:model`」方案多出来的能力——
后者在走默认平台兜底时无从查起别名。

## 组件

### `config`：新增字段

`config.Platform` 增加：

```go
// ModelAliases 是该平台的上游模型名别名表：
// 键 = 客户端可见的模型名，值 = 上游真实模型名。
// 缺省为空表示不改写。
ModelAliases map[string]string `toml:"model_aliases"`
```

`config.LoadConfig` 校验键值非空。

`matcher` 不需要改动：`matcher.Platform(id)` 返回的是 `config.Platform` 的副本，
`ModelAliases` 随副本一起带出。

### `modelalias`（新增包）

包职责单一：把请求体顶层 `model` 字段的值换掉。

```go
// SetModel 返回把 body 顶层 model 字段替换为 model 后的字节。
// body 不是 JSON 对象、没有顶层 model 字段、或 model 不是字符串时，
// 原样返回 body（不改写、不报错）。
func SetModel(body []byte, model string) []byte
```

不返回 error：body 的合法性在 handler 里已经校验过（解析顶层 `model` 失败会先回 400），
走到这里的 body 一定是合法 JSON。因此 `SetModel` 内部遇到任何异常情况都退化为「原样返回」，
不存在需要向上抛错的路径。

**实现手法：偏移拼接，不重建。**

用 `json.Decoder` 逐 token 扫顶层对象，对每个成员用 `json.RawMessage` 取到值的原始字节，
再用 `dec.InputOffset()` 定位该值在 body 中的字节区间（`start = end - len(raw)`），
最后**只替换该区间**，其余字节一个不动。

不采用「收集所有字段再重新序列化」的做法——实测那种做法会丢掉缩进与换行
（122 字节的 pretty body 重建后变 105 字节），「其余字段原样保留」的承诺不成立。
上游或客户端若对 body 做字节级签名/校验就会出问题。

只处理**顶层** `model` 字段，嵌套结构里的 `model` 不动。

顶层出现**重复 `model` 键**（JSON 病态但合法）时，只替换**最后一个**，其余原样保留。

> **实施期修订（已获用户确认）**：本文原稿写的是「重复 `model` 键只替换第一个」。
> 实施期发现别名查找用的是 `json.Unmarshal`（重复键取最后一个生效值），
> 若改写第一个，别名查找命中最后一个的值、被改写的却是第一个的值，
> 上游仍看到旧名——改写等于不生效。因此改为替换最后一个，
> 并与键名大小写不敏感、`null` 忽略等规则一起对齐 `json.Unmarshal`。

替换用的新值经 `json.Marshal` 转义，因此别名值里含引号或特殊字符也是安全的。

目标键的选取规则必须与 `json.Unmarshal` 解到 `struct{ Model string }` 时**完全一致**，
否则「别名查找用的值」与「被改写的键」会错位，改写等于不生效：

| 输入 | `json.Unmarshal` 取值 | 改写目标 |
|---|---|---|
| `{"model":"a"}` | `a` | `model` 的值 |
| `{"Model":"a"}` | `a`（键名大小写不敏感） | `Model` 的值 |
| `{"model":"a","model":"b"}` | `b`（重复键取最后一个） | 最后一个 `model` 的值 |
| `{"model":"a","model":null}` | `a`（null 被忽略） | 第一个 `model` 的值 |
| `{"model":123}` | 反序列化报错（整个请求 400） | 不改写 |

顶层对象必须**完整闭合**（缺右括号、尾逗号等非法 JSON）才改写，否则原样返回。

### `handler`：接线

在平台配置取到之后、`httputil.ReverseProxy` 服务之前：

- 查 `platform.ModelAliases[客户端模型名]`
- 命中且不同时调用 `modelalias.SetModel`
- 把返回的字节挂回 `r.Body`（`io.NopCloser(bytes.NewReader(...))`）
- 同步修正长度：
  - `r.ContentLength = int64(len(新 body))`（**必须**）：出站的 `Content-Length`
    由这个字段生成，字段与实际 body 长度不符时 Go transport 报
    `http: ContentLength=X with Body length Y`。
  - `r.Header.Set("Content-Length", strconv.Itoa(len(新 body)))`（**冗余**）：
    `net/http` 出站时把请求头里的 `Content-Length` 排除在写入之外
    （`reqWriteExcludeHeader`），真正发给上游的 `Content-Length` 由上一个字段生成。
    保留这一行只为请求自洽、便于观测。
  - **必须清掉 `r.TransferEncoding = nil`**：chunked 请求（原本 `ContentLength == -1`、
    `TransferEncoding == ["chunked"]`）只设 `ContentLength` 是不够的——Go transport 里
    `TransferEncoding` 的优先级高于 `ContentLength`，实测上游仍收到
    `TransferEncoding=[chunked]`、`ContentLength=-1` 的长度不明流。置 nil 之后上游才收到
    定长的 `Content-Length: 27`。
    （实测记录：改写前 body 27 字节的 chunked 请求，清 `TransferEncoding` 前上游看到
    `contentLength=-1 headerCL="" TE=[chunked]`，清空后看到 `contentLength=27 headerCL="27" TE=[]`。）

前两条**不等价**：变异测试实测，删掉 `r.ContentLength` 赋值会让 handler 测试挂起并
FAIL，删掉 `Content-Length` 头那一行则测试全绿（上游收到的 `Content-Length` 不变）。
`r.TransferEncoding = nil` 曾长期没有测试看守，已补 chunked 入站用例
（`TestProxyHandler_RewritesModelByPlatformAliasChunked`）。

## 行为边界

| 情况 | 行为 |
|---|---|
| 平台未配 `model_aliases` | 原样转发（现有配置零改动即行为不变） |
| 别名表里没有该模型名 | 原样转发 |
| 别名值与请求里的模型名相同 | 原样转发，不改写 |
| body 不是 JSON 对象 | 原样转发，不报错 |
| body 没有顶层 `model` | 原样转发，不报错 |
| 顶层 `model` 不是字符串 | 原样转发，不报错 |
| 顶层 `model` 重复出现 | 只替换最后一个（与 `json.Unmarshal` 取值一致） |
| 顶层 `model` 键名大小写不同（`Model`/`MODEL`） | 同样改写（与 `json.Unmarshal` 一致） |
| 顶层对象不是合法 JSON（缺右括号、尾逗号） | 原样转发，不报错 |

六个已支持端点统一适用（`model` 字段位置一致）：
`/v1/responses`、`/v1/responses/input_tokens`、`/v1/alpha/search`、
`/v1/chat/completions`、`/v1/messages`、`/v1/messages/count_tokens`。

## 与其它功能的关系

- **请求日志**（`requestlog`）：中间件在 handler 外层，记录的是**原始入站 body**。
  改写只发生在出站方向，日志里看到的仍是客户端发的名字（如 `deepseek-flash`），
  可用于确认「代理改写前客户端发了什么」。
  「代理确实改写了」只能由捕获上游请求的测试来验证，不能靠请求日志推断。
- **失败日志**：`model=` 记客户端侧别名，格式不变。
- **`GET /v1/models`**：列出 `[models]` 的键，客户端可见名不变，不暴露上游真名。
- **热重载**：`model_aliases` 随 `config.Config` 一起被 `LoadConfig` 重新解析，
  `applyReload` 替换 matcher 后新配置立即生效。

## 测试

### `config`

- `model_aliases` 解析正确（子表风格与单行 inline 两种写法）。
- 别名键为空 → `LoadConfig` 报错。
- 别名值为空 → `LoadConfig` 报错。
- 未配置 `model_aliases` → 映射为 nil，不影响其它解析。

### `modelalias`

- 顶层 `model` 被替换，其余字段字节原样保留（含缩进、换行、含逗号的字符串值）。
- 嵌套结构里的 `model` 不被改动。
- 非 JSON 对象 / 缺顶层 `model` / `model` 非字符串 → 原样返回。
- 重复 `model` 键 → 只替换最后一个（与 `json.Unmarshal` 取值一致）。
- 键名大小写不敏感（`Model`）→ 同样改写。
- `null` 值 → 忽略，保留此前的值。
- 顶层对象非法 JSON（缺右括号、尾逗号）→ 原样返回。
- 别名值含引号等特殊字符 → 正确转义。

### `handler`

用捕获上游请求的假上游（现有 `handler/proxy_test.go` 已有该模式）验证：

- 六个端点各自：上游收到的 `model` 是上游真名，其余字段完好。
- 未配别名时上游收到的 body 与入站 body 逐字节相同。
- 别名表未命中时上游收到的 body 与入站 body 逐字节相同。
- `Content-Length` 与实际 body 长度一致（不触发 transport 长度不匹配）。

## 文档

以下三处同步更新（按 `AGENTS.md` 要求，中英文 README 都要改）：

- `README.md`：新增「上游模型名改写（模型别名）」小节，说明配置写法、匹配规则、
  与路由的关系、响应体不改写这一边界。
- `README_EN.md`：同上，英文版。
- `config.toml.example`：加一段注释掉的 `model_aliases` 示例。

## 交付顺序

1. `config`：加字段 + 校验 + 测试
2. `modelalias`：新包 + 测试
3. `handler`：接线 + 测试
4. 文档三处同步

新特性在 worktree `<repo>/.worktrees/<特性名>` 内开发，验收实例用 `:3179` 起的端口，
`TINYPROXYAPI_HOME` 隔离 state 与日志，不影响在用的 `:3178` 实例。
