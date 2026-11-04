# 平台级 RPM 限流与内部排队设计

## 概述

给 TinyProxyAPI 的 platform 增加可选的 RPM（每分钟请求数）限制。

上游账号本身有 RPM 配额（OpenAI / Anthropic 等按账号或项目计），多个本地客户端、多个模型共用同一个平台（即同一个上游 api_key）时，请求会撞上上游的配额并收到 429。本设计让代理在**本地**把超额的请求排队，保证任意滚动 60 秒窗口内发往上游的请求数不超过配置的 rpm。

核心行为：

- **未配置 `rpm`** → 不限流，行为与现在完全一致（零回归风险）。
- **配置了 `rpm`** → 该平台的所有请求共享一个配额；配额耗尽时请求在代理内部排队等待，直到窗口腾出空位再发往上游。

## 目标与非目标

### 目标

1. 保证对上游的请求满足 rpm 限制（任意滚动 60 秒内不超过 rpm 次），不触发上游 429。
2. 排队发生在代理内部，客户端请求不被拒绝、不返回 429。
3. 不配置时行为零变化，未配置 `rpm` 的平台不受任何影响。
4. 配置热重载后新限制立即生效，且不会因为重载而重置已用配额。

### 非目标（本次明确不做）

| 不做的事 | 原因 |
|----------|------|
| 最大并发数（inflight）限制 | 与 RPM 是不同维度的配额，混合会让排队语义变复杂 |
| TPM（每分钟 token 数）限制 | 同上，需要解析响应体才知道 token 数 |
| 排队超时后返回 429 | 已确认「一直等」；且 429 会把问题推回客户端 |
| 令牌桶 / 突发配额 | 令牌桶允许瞬时打满 rpm，可能让某个滚动窗口内总数超限，反而触发上游 429 |
| 限流状态对外暴露（指标接口 / 托盘展示） | 本次只做限流本身 |

## 配置

在 `[platforms]` 的每个平台内联表里新增可选的 `rpm` 字段，与 `base_url` / `api_key` 并列：

```toml
[platforms]
# 配了 rpm = 60 → 该平台共享 60 次/分钟的配额，超出的请求在代理内部排队
"openai"    = { base_url = "https://api.openai.com",    api_key = "sk-...", rpm = 60 }
"anthropic" = { base_url = "https://api.anthropic.com", api_key = "sk-..." }

# 没写 rpm → 不限流，行为与现在完全一样
"relay"     = { base_url = "https://your-relay.example.com", api_key = "sk-..." }
```

语义：

- `rpm` 缺省（0）→ 不限流，代理完全不介入。
- `rpm < 0` → 视为配置错误，加载配置时直接报错（与其他配置项的错误处理一致，避免手滑写负数导致静默失效）。
- `rpm` 是**平台级**的：路由到同一 platform 的所有模型、所有客户端 api_key 共用同一个窗口——它们对应的是上游同一个 api_key 的配额。

注意 `rpm` 写在 `[platforms]` 表内，不涉及顶层 key，无 `allowed_keys` 那种放置位置问题。

## 限流模型：严格滚动窗口

### 定义

对每个限流平台，维护最近 60 秒内**每一次放行**的时间戳集合 `hits`。在时刻 `t` 放行一个请求的条件是：

```
|hits 中落在 (t-60s, t] 的时间戳数量| < rpm
```

即：**任意滚动 60 秒窗口内，放行次数不超过 rpm**。这与上游「N 次/分钟」滚动窗口的判定方式一致。

### 与令牌桶的取舍

同样以 `rpm = 3`、5 个请求在 t=0 同时到达为例：

| 方案 | 行为 | 后果 |
|------|------|------|
| 令牌桶（容量 3） | t=0 发出 3 个，之后每秒补 1 个，第 4 个在 t=20s 发出 | 滚动 60 秒窗口内总数可达 4~5 次 → **可能真的触发上游 429** |
| 严格滚动窗口（本设计） | t=0 发出 3 个，第 4、5 个等到 t=60s（旧请求滑出窗口）一起发出 | 任何窗口内都不超过 3 次 → 永不超限 |

代价是突发流量会在本地攒队，按窗口边界成批发出。对「保护上游不被 429」这个目标而言，这个代价是划算的。

### 排队语义

- **FIFO**：等待队列按请求入队顺序放行，先到的请求先发往上游。
- **一直等**：没有排队上限，没有超时拒绝。客户端连接在等待期间保持打开。
- **可取消**：客户端在等待期间断开连接（`r.Context()` 被取消）时，该请求立刻从等待队列中移除，**不占用配额**，handler 直接返回不再写响应。

### 计数口径

只有**真正放行到上游**的请求计入窗口。计数点在「取得槽位、放行那一刻」：

| 情形 | 是否计入 |
|------|----------|
| 鉴权失败（401）、模型未配置（404）、body 解析失败（400） | 不计入（根本没发往上游） |
| 放行到上游，上游返回 2xx | 计入 |
| 放行到上游，上游返回 4xx / 5xx | 计入（请求已经发出去了） |
| 排队期间客户端断开 | 不计入（从未发出） |

`/v1/messages/count_tokens`、`/v1/responses/input_tokens` 也是发往上游的请求，同样计入。

## 限流器设计

### 概念模型

限流器挂在 **platform** 这一层，与平台配置一一对应。`matcher` 负责把 (协议, 模型) 映射到 platform，handler 拿到 platform 后再向限流器申请槽位。

```
客户端请求
  → 本地鉴权（allowed_keys）
  → matcher.Match(protocol, model) → platform id + platform 配置
  → platform.rpm > 0 ? 申请槽位（排队等待） : 跳过
  → 放行到上游
```

### 数据结构

新增包 `limiter`：

```
limiter/
  limiter.go      限流器与窗口算法
  limiter_test.go
```

核心类型：

- `Limiter` —— 单个平台的滚动窗口限流器。持有 mutex、窗口长度（默认 60s，**可注入**）、当前上限 `rpm`、窗口内放行时间戳队列 `hits`、等待队列（按入队顺序排列的等待者）。
- `Registry` —— 按 platform id 索引限流器的注册表。**跨配置热重载存活**：同一个 platform id 始终复用同一个 `Limiter`，因此窗口历史不会因重载而丢失。

**窗口长度可注入**：`NewRegistry` / `NewLimiter` 接受窗口长度参数，默认 60s。测试用短窗口（如 50ms）即可确定性地验证排队行为，不必真的等 60 秒。生产代码一律用默认值。

### 申请槽位的流程

`Registry.Acquire(ctx, platformID, rpm) (Result, error)`：

1. 取出（不存在则创建）该 platform 的 `Limiter`：
   - **已存在** → 使用其当前上限（该上限只由热重载时的 `SetLimits` 更新）。
   - **不存在** → 用本次传入的 `rpm` 创建（首次访问某个平台的兜底路径）。
   - 这样「上限」由配置重载单向驱动，请求侧不会把上限改回旧值（见「热重载行为」）。
2. 调用 `Limiter.Acquire(ctx)`：
   - 清理窗口外（超过窗口长度）的旧时间戳。
   - 若当前没有等待者、且窗口内计数 < rpm → 立即记录时间戳并返回（快路径，不入队）。
   - 否则把该请求追加到等待队列尾部，等待直到被放行。
3. 放行由限流器内部的调度逻辑按 FIFO 依次完成：窗口腾出空位时，从队首依次取出等待者，记录时间戳并通知其继续。

`Result` 携带日志所需的信息：

```
Result{ Waited bool, WaitedFor time.Duration, WindowCount int, QueueLen int }
```

### 取消处理

等待中的请求同时监听两个信号：被放行，或 `ctx.Done()`。若后者先发生，请求从等待队列中移除并返回错误，handler 随即结束该请求（不写响应——客户端已经不在了）。

若放行与取消几乎同时发生，以「已放行」为准（槽位已占用但请求可能没发出，属于安全方向：只会少发，不会超发）。

### 窗口上限变更

`rpm` 改变时（热重载）：

- **保留**已有的窗口历史，不清零。清零会让改配置的瞬间向上游倾泻一批请求，可能直接打爆上游。
- 上限是**限流器的共享状态**：已放行的请求不改；**已在排队等待的请求按新的上限放行**。
  - 调小（如 60 → 10）：等待队列会变长，直到窗口内计数降到新上限以下才继续放行。这样「降上限」才真正起到保护上游的作用。
  - 调大（如 60 → 120）：窗口内计数低于新上限时立即放行更多请求，无需等满 60 秒。

## 热重载行为

- 现有热重载机制（配置文件变化 / SIGHUP → `config.LoadConfig` → `h.Update(matcher.NewMatcher(newCfg))`）不变。
- 限流器注册表**不随重载重建**：按 platform id 复用 `Limiter`，只更新上限值。
- **上限同步由重载方显式推送**：重载成功后，main 遍历新配置调用 `registry.SetLimits(map[string]int)`（platform id → rpm）更新各平台的上限，保留窗口历史。
  - 不在 map 中的平台保持原值（其 `Limiter` 保留，便于之后重新配置 rpm 时延续窗口历史）。
  - 请求侧**不**回写上限，因此不存在「重载前读到旧 matcher 的请求把上限改回旧值」的竞态。
- `rpm` 被删除（变为不限流）→ `SetLimits` 把该平台上限置为 0，限流器随即不再限流；同时 handler 侧对 `rpm <= 0` 的平台直接跳过申请。
- 正在排队的请求按**当前（新）上限**放行（见「窗口上限变更」）。

## 代码改动

### `config` 包

- `Platform` 结构体新增两个字段：

```go
type Platform struct {
    BaseURL string `toml:"base_url"`
    APIKey  string `toml:"api_key"`
    RPM     int    `toml:"rpm"`
    // ID 是该平台在 [platforms] 中的 key，由 matcher 填充。
    // 带 toml:"-" 以免 go-toml 把平台表里的 id key 当成配置解析。
    ID string `toml:"-"`
}
```

- `LoadConfig` 在装配 `Platforms` 时校验 `rpm >= 0`，负数返回错误（错误信息沿用现有 `config: ...` 风格）。

### `matcher` 包

handler 需要用 **platform id** 去查限流器。当前 `Match` 返回 `*config.Platform`，不带 id。

选定方案：**由 `matcher.Match` 在返回前填充 `platform.ID = platformID`**。

- `Match` 手里本来就有 platform id（`m.cfg.Platforms[platformID]` 的 key）。
- 签名不变，现有 matcher 测试无需改动。
- 对**任何** `config.Config` 的构造方式都正确——包括测试里手工字面量构造 `config.Config{Platforms: map[string]config.Platform{...}}`（这类构造绕过 `LoadConfig`，若由 `LoadConfig` 填 ID 会得到空串，导致所有平台串进同一个限流桶）。

### `handler` 包

- `ProxyHandler` 增加限流器注册表（`*limiter.Registry`），由 main 注入。
- `NewProxyHandler(m *matcher.Matcher, registry *limiter.Registry)`：**`registry` 为 nil 时视为不限流**（等价于所有平台都没有 rpm），现有调用点只需机械补一个 `nil`，行为零变化。
- 在鉴权通过、拿到 platform 之后、构造 `ReverseProxy` 之前插入槽位申请：

```
platform, err := m.Match(protocol, reqBody.Model)
...（现有错误处理不变）
...（现有鉴权不变）
if platform.RPM > 0 {
    result, err := h.limiters.Acquire(r.Context(), platform.ID, platform.RPM)
    if err != nil {
        return   // 客户端在排队期间断开，无需写响应
    }
    if result.Waited {
        log.Printf("platform %s rate-limited: waited %s (window count %d, queue %d)",
            platform.ID, result.WaitedFor, result.WindowCount, result.QueueLen)
    }
}
...（现有 ReverseProxy 转发逻辑不变）
```

- `platform.RPM <= 0` 的平台走跳过分支，整条路径与现在完全一致。
- `h.limiters` 为 nil 时同样跳过申请。

### `main` 包

- 创建 `limiter.NewRegistry()`（默认 60s 窗口），注入 `handler.NewProxyHandler`。
- 启动时用初始配置调用一次 `registry.SetLimits(...)`。
- 热重载成功后同样调用 `registry.SetLimits(...)`，**不重建 registry**（保证窗口历史跨重载保留）。

### 可观测性

- 排队等待的日志由 **handler 打**（`limiter` 包不直接依赖日志设施）：仅在 `Result.Waited` 为真时输出一行，包含平台 id、等待时长、窗口内当前计数、等待队列长度；没有发生等待时不输出，避免高频场景刷屏。
- 使用标准库 `log` 包即可——`main.go` 已通过 `log.SetOutput(&logWriter{...})` 把日志重定向到托盘日志窗口。
- 单测中若不希望日志噪音，可在测试里 `log.SetOutput(io.Discard)`。

### 文档

- `config.toml.example`：在 `[platforms]` 段落加 `rpm` 的注释示例。
- `README.md` / `README_EN.md`：在配置说明处增加 `rpm` 字段的含义与排队行为说明（两个语言版本都要改）。

## 测试要点

### `limiter` 包单元测试

用**短窗口**（如 50ms）避免测试真的等 60 秒。

- 快路径：不限流（上限 0）时立即返回，不产生等待。
- 窗口内计数：上限 3 时前 3 次立即通过，第 4 次阻塞，直到窗口腾出空位才返回。断言方式：第 4 次的返回时刻 ≥ 第 1 次的放行时刻 + 窗口长度（留少量容差）。
- 取消：等待中的请求 `ctx` 取消后，`Acquire` 返回错误，且**不占用配额**（取消后窗口计数不增加，后续请求不受影响）。
- FIFO：多个请求同时等待时，放行顺序与入队顺序一致。
- 上限变更：调大上限后窗口历史保留、不必等满窗口即可多放行；调小上限后新的等待者必须等窗口降到新上限以下。
- 注册表复用：同一 platform id 二次访问使用同一个 `Limiter`（窗口历史延续）；不同 platform id 互不影响。
- `SetLimits` 不在 map 中的平台保持原值。

### `handler` 集成测试

- 现有测试全部保持通过（未配置 `rpm` 的平台行为不变；调用点补 `nil` registry）。
- 配置了 `rpm` 的平台：第 N+1 个请求被延迟——断言上游收到的请求**全部到达**（只是时间被拉开），且第 N+1 个的到达时刻晚于第 1 个。
- 客户端在排队期间断开：handler 结束请求，不 panic，不写响应。

### `config` 单元测试

- `rpm` 正常解析。
- `rpm` 缺省 → 0（不限流）。
- `rpm` 为负 → 加载报错。

## 风险与边界

| 风险 | 说明 / 处理 |
|------|-------------|
| 客户端自身超时 | Codex CLI 等客户端可能有自己的超时，「一直等」在实践中可能表现为请求没等到就被客户端断开。已通过 `ctx` 取消处理：断开的请求会从队列撤出、不占配额，但这次请求确实失败了 |
| 队列无上限 | 持续过载时等待队列会增长，每个等待请求持有已读入内存的 body。这是「一直等」这一需求的直接后果，本次接受 |
| 窗口边界的成批发出 | 严格滚动窗口允许在窗口边界瞬间放行一批（如 rpm=3 时 3 个请求在 t=0 和 t=60s 各发 3 个）。任何单个 60 秒窗口内仍不超过 rpm，符合上游判定 |
| 多进程部署 | 限流状态在进程内存中，多实例部署时每个实例各算各的。本项目是单实例桌面应用，不涉及 |
| 上限调整的时机 | 上限只在热重载时更新，运行期改配置文件后需要等重载完成才生效（与平台 base_url / api_key 的生效时机一致） |
