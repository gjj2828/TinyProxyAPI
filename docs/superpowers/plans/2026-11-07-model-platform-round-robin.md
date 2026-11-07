# 模型多平台顺序轮询实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use subagent-driven-development (recommended) or executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 让一个模型名可按配置顺序映射到多个 platform，并在请求之间严格轮询这些 platform，以利用多个上游账号的独立 RPM 配额。

**Architecture:** `config` 把模型映射统一解析为候选 platform ID 列表；`matcher` 返回候选列表及其来源（通用／协议专用／默认）；新增 `routing` 包保存跨热重载存活的轮询位置；`handler` 在客户端鉴权通过后选择 platform，并保持零重试语义。失败结果由 `handler` 的状态包装器统一记录，`GET /v1/models` 用逗号分隔的完整候选列表填充 `owned_by`。

**Tech Stack:** Go 1.26.5、标准库 `net/http` / `httputil.ReverseProxy` / `log` / `slices`、项目现有 `pelletier/go-toml/v2`。

**Spec:** `docs/superpowers/specs/2026-11-07-model-platform-round-robin-design.md`（实施中若发现设计与实现冲突，先修改 spec 并让用户确认，再修改代码）。

## Global Constraints

- 平台：Windows；Go 1.26.5。
- 不新增第三方依赖，只使用标准库与项目现有依赖。
- 注释、文档用中文；commit message 使用 Conventional Commits 英文格式。
- 新特性只在 worktree `D:\Documents\Projects\TinyProxyAPI\.worktrees\model-platform-round-robin`、分支 `feature/model-platform-round-robin` 中开发；不得停止或修改日常运行的主实例。
- `[models]` 与 `[models.<protocol>]` 支持单字符串和字符串数组；字符串等价于单元素列表。
- 空数组、空数组元素、非字符串元素是配置错误；未知 platform ID 不在加载阶段报错。
- `[default].platform` 仍只支持单个 platform，不参与轮询。
- 轮询严格按配置顺序执行；不重试、不自动改投、不做健康检查、不跳过 RPM 已满的 platform。
- 轮询状态身份是“生效协议 + 映射来源 + 模型名”；通用映射与协议专用映射分别保存状态。
- 客户端鉴权失败不推进轮询；已鉴权请求选中不存在的 platform 时返回 404 并推进轮询。
- 所有最终非 `2xx` 响应写失败日志；成功请求不写该日志；日志写入失败不得影响响应。
- RPM 仍按 platform ID 独立限流，选中后在该 platform 队列中等待。
- 热重载时列表不变则保留轮询位置，列表改变则从第一个 platform 重新开始；删除专用映射后恢复通用映射保留的位置。
- 每个 Task 结束至少提交一次，commit 只包含本 Task 的文件。

## Review Focus

以下边界最容易在真实使用中出错；对应 Task 必须保留这些断言：

1. **通用映射与协议专用映射同名共存** → 两份轮询位置互不覆盖；删除专用映射后通用映射恢复自己的位置，而不是从第一个 platform 重来。（Task 2）
2. **同一个通用模型被多个协议访问** → 每个协议内部独立轮询，不能跨协议共享位置。（Task 1、Task 2）
3. **缺失 platform 与错误客户端 Key 同时出现** → 未鉴权请求先返回 401 且不推进；鉴权通过后返回 404 并推进，下一请求使用下一个候选。（Task 2）
4. **并发请求同时命中同一模型** → 每个请求取得不同的轮询位置，不能重复占用同一候选或产生数据竞争。（Task 1）
5. **配置热重载** → 相同列表继续原位置；列表变化从新列表开头；删除专用映射恢复通用映射原位置。（Task 1、Task 2）
6. **上游流式响应或非 2xx** → 状态捕获不能破坏 flush／连接控制；非 2xx 只记录一次失败日志；流式传输中断仍带 platform 上下文。（Task 3）
7. **数组配置写错** → 空数组、空元素、混合类型必须在加载／热重载阶段失败，不能静默退回单平台。（Task 2）

---

## File Structure

| 文件 | 责任 |
|---|---|
| `routing/routing.go`（新建） | 路由来源、轮询键、候选列表状态与并发安全的轮询注册表 |
| `routing/routing_test.go`（新建） | 轮询顺序、状态隔离、列表变化、并发唯一性测试 |
| `config/loader.go`（修改） | 把模型映射解析为 `[]string` 候选列表并校验数组 |
| `config/loader_test.go`（修改） | 单值／数组／协议表／非法数组的加载测试 |
| `matcher/matcher.go`（修改） | 返回候选列表与映射来源；按 ID 解析平台；合并模型列表 |
| `matcher/matcher_test.go`（修改） | 通用／专用／默认来源、优先级与模型列表测试 |
| `handler/proxy.go`（修改） | 鉴权后选择轮询 platform、零重试转发、失败日志与 `owned_by` 集成 |
| `handler/proxy_test.go`（修改） | 轮询、失败、RPM、热重载、日志和模型列表集成测试 |
| `handler/failurelog.go`（新建） | 响应状态包装、失败日志格式化、流式接口保留 |
| `handler/failurelog_test.go`（新建） | 状态捕获、失败日志、`ResponseController` 兼容性测试 |
| `main.go`（修改） | 创建并注入跨热重载存活的 `routing.Registry` |
| `main_test.go`（修改） | 热重载后轮询位置保持／重置／恢复测试；更新测试配置类型 |
| `config.toml.example`（修改） | 单值与数组映射示例、轮询语义和零重试提示 |
| `README.md` / `README_EN.md`（修改） | 多平台轮询配置、状态隔离、RPM 与失败日志说明 |

---

### Task 1: `routing` 包——轮询状态与并发安全

**Files:**
- Create: `routing/routing.go`
- Create: `routing/routing_test.go`

**Interfaces:**
- Consumes: 无
- Produces（后续 Task 必须使用这些名字与签名）：
  - `type Source string`
  - `const SourceDefault Source = "default"`
  - `const SourceGeneric Source = "generic"`
  - `const SourceProtocol Source = "protocol"`
  - `type Key struct { Protocol string; Source Source; Model string }`
  - `type Registry struct`（字段不导出）
  - `func NewRegistry() *Registry`
  - `func (r *Registry) Next(key Key, platformIDs []string) (string, bool)`；`bool == false` 只表示候选列表为空

- [ ] **Step 1: 写失败的轮询顺序与隔离测试**

在 `routing/routing_test.go` 写以下测试：

```go
func TestRegistryNextCyclesInOrder(t *testing.T)
func TestRegistrySeparatesProtocolSourceAndModel(t *testing.T)
func TestRegistryKeepsPositionWhenListUnchanged(t *testing.T)
func TestRegistryResetsWhenListChanges(t *testing.T)
func TestRegistryConcurrentNextAssignsUniquePositions(t *testing.T)
```

断言必须精确到以下值：

- `Next(Key{Protocol: "openai", Source: SourceGeneric, Model: "m"}, []string{"A", "B", "C"})` 连续返回 `A`、`B`、`C`、`A`。
- 协议、来源、模型任一不同的键互不影响；通用与专用来源分别从各自列表第一个开始。
- 同一键用相同列表再次调用时，从上次位置的下一个继续；列表变为 `["X", "Y"]` 后第一次必须返回 `X`。
- 并发测试启动 100 个 goroutine，对三元素列表调用 100 次；收集结果后每个元素的出现次数差不超过 1，且总数为 100。

- [ ] **Step 2: 运行测试，确认因缺少实现而失败**

Run: `go test ./routing -run TestRegistry -count=1`

Expected: FAIL，编译错误指出 `NewRegistry`、`Key` 或 `Next` 未定义。

- [ ] **Step 3: 实现最小轮询注册表**

在 `routing/routing.go` 实现：

- `Registry` 使用一个 `sync.Mutex` 保护 `map[Key]state`；`state` 保存候选列表副本与下一位置。
- `Next` 在锁内比较保存的列表与本次列表；使用 `slices.Equal` 判断相同，相同则保留位置，不同则用新列表副本和位置 0 覆盖旧状态。
- 返回当前候选后把下一位置按 `mod len(platformIDs)` 推进；复制传入列表，避免调用方后续修改影响状态。
- 空列表返回 `("", false)`，不写状态。

- [ ] **Step 4: 运行单元测试与竞态检测**

Run: `go test ./routing -count=1`

Expected: PASS。

Run: `go test -race ./routing -count=1`

Expected: PASS，且无 data race 报告。

- [ ] **Step 5: 提交**

```bash
git add routing/routing.go routing/routing_test.go
git commit -m "feat: add routing rotation registry"
```

---

### Task 2: 配置候选列表并接入严格顺序轮询

**Files:**
- Modify: `config/loader.go`
- Modify: `config/loader_test.go`
- Modify: `matcher/matcher.go`
- Modify: `matcher/matcher_test.go`
- Modify: `handler/proxy.go`
- Modify: `handler/proxy_test.go`
- Modify: `main.go`
- Modify: `main_test.go`

**Interfaces:**
- Consumes: Task 1 的 `routing.Source`、`routing.Key`、`routing.Registry`、`routing.NewRegistry`
- Produces:
  - `config.Config.Models map[string][]string`
  - `config.Config.ModelsByProtocol map[string]map[string][]string`
  - `matcher.Route { PlatformIDs []string; Source routing.Source }`
  - `func (m *Matcher) Match(protocol, model string) (matcher.Route, error)`
  - `func (m *Matcher) Platform(platformID string) (config.Platform, bool)`；返回的副本必须填充 `Platform.ID`
  - `func (m *Matcher) GetModels() map[string][]string`
  - `func NewProxyHandler(m *matcher.Matcher, registry *limiter.Registry, rotator *routing.Registry) *ProxyHandler`；`rotator == nil` 时内部创建新注册表
  - `func (h *ProxyHandler) Update(m *matcher.Matcher)` 仍只替换 matcher，不替换 rotator

- [ ] **Step 1: 写配置解析失败测试**

在 `config/loader_test.go` 增加：

```go
func TestLoadConfig_ModelPlatformLists(t *testing.T)
func TestLoadConfig_ProtocolModelPlatformLists(t *testing.T)
func TestLoadConfig_EmptyModelPlatformListFails(t *testing.T)
func TestLoadConfig_EmptyModelPlatformIDFails(t *testing.T)
func TestLoadConfig_InvalidModelPlatformListElementFails(t *testing.T)
```

测试配置固定使用：

```toml
[models]
"single" = "p1"
"list" = ["p1", "p2", "p3"]

[models.openai]
"protocol-list" = ["q1", "q2"]
```

断言：

- `single` 解析为 `[]string{"p1"}`；`list` 顺序严格为 `p1, p2, p3`；协议列表为 `q1, q2`。
- 空数组错误包含 `[models].list` 与 `non-empty array`。
- 空元素错误包含 `[models].list` 与 `platform id must not be empty`。
- 非字符串元素错误包含 `[models].list` 与 `platform id string`。

协议子表的错误前缀必须是 `[models.openai]`。

- [ ] **Step 2: 运行配置测试，确认失败**

Run: `go test ./config -run 'TestLoadConfig_(ModelPlatformLists|ProtocolModelPlatformLists|EmptyModelPlatform|InvalidModelPlatform)' -count=1`

Expected: FAIL，现有解析器不接受数组或内部类型仍为单字符串。

- [ ] **Step 3: 实现配置归一化**

在 `config/loader.go`：

- 把 `Config.Models` 与 `Config.ModelsByProtocol` 改成 `[]string` 类型。
- 新增私有函数 `parsePlatformIDs(scope, model string, value any) ([]string, error)`：接受字符串、`[]any` 与 `[]string`；字符串保持现有兼容行为；数组必须非空且元素为非空字符串。
- 错误文本固定包含 scope、model 与具体原因；通用映射 scope 为 `models`，协议映射 scope 为 `models.<protocol>`。
- `[models]` 的 map 值为普通 map 时仍按协议子表处理；协议子表内的值也走同一个 `parsePlatformIDs`。

- [ ] **Step 4: 运行配置测试，确认通过**

Run: `go test ./config -count=1`

Expected: PASS。

- [ ] **Step 5: 写 matcher 来源与优先级失败测试**

在 `matcher/matcher_test.go` 增加：

```go
func TestMatcherMatchReturnsGenericSource(t *testing.T)
func TestMatcherMatchReturnsProtocolSource(t *testing.T)
func TestMatcherMatchReturnsDefaultSource(t *testing.T)
func TestMatcherPlatformFillsIDWithoutMutatingConfig(t *testing.T)
func TestMatcherGetModelsReturnsListsAndPrefersGeneric(t *testing.T)
```

断言：

- 通用映射返回 `routing.SourceGeneric` 与原顺序候选列表。
- 协议专用映射优先于同名通用映射，并返回 `routing.SourceProtocol`。
- 无模型映射但有默认平台时返回 `routing.SourceDefault` 与 `[]string{defaultID}`。
- `Platform("p1")` 返回的 `ID == "p1"`，但 `cfg.Platforms["p1"].ID` 仍为空。
- `GetModels` 对多平台模型返回完整列表；同一模型同时有通用与协议映射时，通用列表胜出，与现有展示规则一致。

- [ ] **Step 6: 运行 matcher 测试，确认失败**

Run: `go test ./matcher -run 'TestMatcher' -count=1`

Expected: FAIL，`Match` 尚未返回 `matcher.Route`。

- [ ] **Step 7: 实现 matcher 路由解析**

在 `matcher/matcher.go`：

- 新增 `type Route struct { PlatformIDs []string; Source routing.Source }`；`matcher` 导入 `routing` 只为复用来源常量与类型。
- `Match` 只解析候选列表与来源，不校验候选 platform 是否存在。
- 删除旧的“返回一个 platform”路径及不再使用的 `ErrPlatformNotFound`；未知 platform 留给 handler 在鉴权后处理。
- `Platform` 从 `cfg.Platforms` 取值副本并填 `ID`。
- `GetModels` 合并通用与协议列表；通用条目优先；返回切片副本。

- [ ] **Step 8: 写 handler 轮询、零重试与鉴权边界失败测试**

在 `handler/proxy_test.go` 增加：

```go
func TestProxyHandlerRoundRobinAcrossPlatforms(t *testing.T)
func TestProxyHandlerNoRetryAfterUpstreamFailure(t *testing.T)
func TestProxyHandlerConnectionFailureDoesNotFailOver(t *testing.T)
func TestProxyHandlerAuthFailureDoesNotAdvanceRotation(t *testing.T)
func TestProxyHandlerMissingPlatformAfterAuthAdvancesRotation(t *testing.T)
func TestProxyHandlerGenericAndProtocolRotationAreIndependent(t *testing.T)
func TestProxyHandlerGenericRotationIsPerProtocol(t *testing.T)
func TestProxyHandlerRPMDoesNotSkipSelectedPlatform(t *testing.T)
```

关键断言：

- 两个本地 `httptest.Server` 依次收到 4 个请求，上游观察到的顺序是 `A, B, A, B`。
- A 返回 500 时，响应仍为 500，B 的命中数为 0。
- A 不可连接时响应为 502，B 的命中数为 0。
- 错误 Key 请求返回 401；随后正确 Key 的请求仍走候选列表第一个 platform。
- 候选为 `["missing", "up"]` 时：无 Key 返回 401；正确 Key 返回 404；再一个正确 Key 请求命中 `up`。
- 同名通用列表 `[A,B]` 与 OpenAI 专用列表 `[C,D]`：OpenAI 请求依次命中 `C,D`；Responses 请求依次命中 `A,B`。
- 通用列表 `[A,B]` 在 OpenAI 下连续两次命中 `A,A`；Anthropic 下第一次也命中 `A`，证明各协议独立。
- 列表 `[A,B]` 且 A 的 RPM 为 1、B 不限流时，前三次请求依次选择 A、B、A；第三次必须在 A 等待，不能因为 A 配额已满而跳到 B。

- [ ] **Step 9: 运行 handler 新测试，确认失败**

Run: `go test ./handler -run 'TestProxyHandler(RoundRobin|NoRetry|ConnectionFailure|AuthFailure|MissingPlatform|GenericAndProtocol|GenericRotation|RPMDoesNot)' -count=1`

Expected: FAIL，现有 handler 尚未选择列表或注入轮询注册表。

- [ ] **Step 10: 实现 handler 严格轮询**

在 `handler/proxy.go`：

- `ProxyHandler` 增加 `rotator *routing.Registry`；`NewProxyHandler` 接收它，nil 时创建新实例；`Update` 不替换它。
- 请求顺序改为：解析 body → `Match` 得到 route → 客户端鉴权 → `rotator.Next` 选择并推进 → `Platform` 查配置 → RPM 等待 → 转发。
- `rotator.Next` 使用键 `{Protocol: protocol, Source: route.Source, Model: reqBody.Model}`。
- 未知 platform 返回 404，错误体必须包含实际 ID `missing`；不访问上游、不申请 RPM 槽位。
- 保持零重试：上游状态原样转发，连接失败仍为 502，不调用下一个候选。

在 `main.go`：

- 创建 `rotator := routing.NewRegistry()`，与 handler 一起创建；`applyReload` 继续只替换 matcher，因此 rotator 跨热重载存活。
- 所有 `NewProxyHandler` 调用点补第三个参数；测试可传 `nil`，生产 main 传共享实例。

- [ ] **Step 11: 运行 core 包测试，确认通过**

Run: `go test ./config ./matcher ./routing ./handler -count=1`

Expected: PASS。

- [ ] **Step 12: 写并运行热重载位置测试**

在 `main_test.go` 增加：

```go
func TestHotReloadRoundRobinKeepsPositionWhenListUnchanged(t *testing.T)
func TestHotReloadRoundRobinResetsWhenListChanges(t *testing.T)
func TestHotReloadRoundRobinRestoresGenericPosition(t *testing.T)
```

断言：

- 同一 handler 先请求命中 A，再 `Update` 同列表 matcher，下一请求命中 B。
- `Update` 为新列表 `["X","Y"]` 后，下一请求命中 X。
- 通用 `[A,B]` 已被 OpenAI 专用 `[C,D]` 覆盖时，专用请求命中 C；删除专用映射后，通用请求恢复命中 B，而不是 A。

Run: `go test . -run 'TestHotReloadRoundRobin' -count=1`

Expected: PASS。

- [ ] **Step 13: 运行全仓测试与竞态检测**

Run: `go test ./... -count=1`

Expected: PASS。

Run: `go test -race ./routing ./handler . -count=1`

Expected: PASS，且无 data race 报告。

- [ ] **Step 14: 提交**

```bash
git add config/loader.go config/loader_test.go matcher/matcher.go matcher/matcher_test.go routing handler/proxy.go handler/proxy_test.go main.go main_test.go
git commit -m "feat: route models across platforms in order"
```

---

### Task 3: 失败日志与模型列表展示

**Files:**
- Create: `handler/failurelog.go`
- Create: `handler/failurelog_test.go`
- Modify: `handler/proxy.go`
- Modify: `handler/proxy_test.go`

**Interfaces:**
- Consumes: Task 2 的 `ProxyHandler`、协议常量和 platform ID
- Produces:
  - `type requestOutcome struct { protocol, model, platformID string; status int; err error }`
  - `type statusWriter struct { http.ResponseWriter; outcome *requestOutcome }`
  - `func (w *statusWriter) WriteHeader(status int)`
  - `func (w *statusWriter) Write(p []byte) (int, error)`
  - `func (w *statusWriter) Unwrap() http.ResponseWriter`
  - `func logRequestFailure(outcome *requestOutcome)`

- [ ] **Step 1: 写状态包装与日志格式失败测试**

在 `handler/failurelog_test.go` 写：

```go
func TestStatusWriterCapturesFirstStatus(t *testing.T)
func TestStatusWriterDefaultsTo200(t *testing.T)
func TestStatusWriterPreservesResponseControllerInterfaces(t *testing.T)
func TestLogRequestFailureFormatsFields(t *testing.T)
```

断言：

- 首次 `WriteHeader(429)` 记录 429；再次 `WriteHeader(500)` 仍记录 429。
- 只调用 `Write` 时状态为 200。
- `http.NewResponseController(statusWriter).Flush()` 能调用到底层 `http.Flusher`；`Unwrap()` 返回原始 writer。
- 失败日志精确包含 `proxy request failed: protocol=openai model=m platform=p status=429`；有错误时追加 ` error="..."`；空字段写 `-`。

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test ./handler -run 'Test(StatusWriter|LogRequestFailure)' -count=1`

Expected: FAIL，类型与函数尚未定义。

- [ ] **Step 3: 实现状态包装与失败日志**

在 `handler/failurelog.go`：

- `statusWriter.WriteHeader` 只捕获第一次状态码，但仍把调用交给底层 writer。
- `statusWriter.Write` 在未显式写状态时记录 200。
- `Unwrap` 返回底层 writer，使 `http.ResponseController` 能继续找到 `Flusher`、`Hijacker` 等可选接口。
- `logRequestFailure` 仅在状态码不在 `[200,300)` 时输出；状态码 0 表示 handler 未显式写响应，按 200 处理；空 protocol／model／platform 使用 `-`。

- [ ] **Step 4: 写 handler 端到端失败日志测试**

在 `handler/proxy_test.go` 增加：

```go
func TestProxyHandlerLogsAllNon2xxResponses(t *testing.T)
func TestProxyHandlerDoesNotLogSuccessfulResponse(t *testing.T)
func TestProxyHandlerLogsTransportErrorWithPlatform(t *testing.T)
func TestProxyHandlerLogsStreamingErrorWithPlatform(t *testing.T)
func TestProxyHandlerLogsUnknownPath(t *testing.T)
```

测试中临时把标准库 `log` 输出指向 `bytes.Buffer`，并在 `defer` 中恢复。

断言：

- 本地 400、401、404 与上游 429、500 都各产生一行失败日志；行内包含协议、模型、platform 与状态码。
- 200 响应不产生 `proxy request failed`。
- 连接失败产生 `status=502` 与底层 `error="..."`，并包含 platform ID。
- 上游先发送 200 响应头和部分正文再中断连接时，日志包含 `proxy upstream error`、模型与 platform ID；不得触发重试。
- 未知路径的 404 产生日志，字段为 `protocol=- model=- platform=- status=404`。

- [ ] **Step 5: 运行失败日志测试，确认失败**

Run: `go test ./handler -run 'TestProxyHandler(Log|DoesNotLog)' -count=1`

Expected: FAIL，handler 尚未记录失败日志。

- [ ] **Step 6: 把状态捕获接入所有响应路径**

在 `handler/proxy.go`：

- `ServeHTTP` 入口创建 `requestOutcome`，初始 platform 为 `-`；用 `statusWriter` 包装传入的 `ResponseWriter`，后续所有本地返回与上游转发都使用包装后的 writer。
- `defer logRequestFailure(outcome)`，确保未知路径、方法不支持和所有早期返回都覆盖。
- 支持的 POST 路径填入实际 protocol 与 model；选中 platform 后填入实际 platform ID。
- 自定义 `ReverseProxy.ErrorHandler`：记录 `outcome.err` 并写 502，不自行重复输出日志。
- 设置 `ReverseProxy.ErrorLog`，前缀必须包含 protocol、model、platform，用于流式响应中途断开等无法改写状态码的错误；logger 使用 `log.Writer()` 与 `log.Flags()`，确保写入现有日志出口。
- 不改变任何响应体、状态码或零重试行为。

- [ ] **Step 7: 写并实现多平台 `owned_by` 测试**

在 `handler/proxy_test.go` 增加：

```go
func TestProxyHandlerListModelsJoinsPlatformIDs(t *testing.T)
```

断言多平台模型的 `owned_by == "agnes,agnes-01,agnes-02"`，单平台仍是 `"agnes"`；随后把 `handleListModels` 的 `OwnedBy` 改为 `strings.Join(platformIDs, ",")`。

- [ ] **Step 8: 运行 handler 测试与竞态检测**

Run: `go test ./handler -count=1`

Expected: PASS。

Run: `go test -race ./handler -count=1`

Expected: PASS，且无 data race 报告。

- [ ] **Step 9: 提交**

```bash
git add handler/failurelog.go handler/failurelog_test.go handler/proxy.go handler/proxy_test.go
git commit -m "feat: log failed proxy requests"
```

---

### Task 4: 文档、完整验证与隔离验收

**Files:**
- Modify: `config.toml.example`
- Modify: `README.md`
- Modify: `README_EN.md`

**Interfaces:**
- Consumes: Task 1-3 的最终配置与行为
- Produces: 用户可发现的配置说明与经过验证的发布候选

- [ ] **Step 1: 更新示例配置**

在 `config.toml.example` 的 `[models]` 注释中加入：

```toml
# 字符串表示单平台；数组表示按顺序轮询多个平台（失败也不改投）。
# "agnes-3.0-flash" = ["agnes", "agnes-01", "agnes-02"]
```

同时说明 `[models.<protocol>]` 同样支持数组，`[default].platform` 仍只能是单平台。

- [ ] **Step 2: 更新中文 README**

在 `README.md` 的协议说明之后增加“多平台顺序轮询”一节，明确写出：

- 字符串与数组两种配置格式及完整示例。
- 请求严格按数组顺序循环，每个模型、每个协议、通用与专用映射分别维护位置。
- 失败不重试、不改投；失败后下一请求继续正常轮转。
- 鉴权失败不推进位置；缺失 platform 在鉴权通过后返回 404 并推进。
- RPM 在选中的 platform 上排队，不跳过。
- 每个轮询 platform 应代表独立上游账号／配额；多个 ID 指向同一 API Key 不会共享本地限流桶。
- 所有非 2xx 响应会记录协议、模型、platform 与状态码；成功请求不记录。

- [ ] **Step 3: 同步英文 README**

在 `README_EN.md` 的对应位置增加语义完全一致的英文说明；不得只改中文版。

- [ ] **Step 4: 运行格式与静态检查**

Run: `gofmt -l .`

Expected: 无输出。

Run: `go vet ./...`

Expected: PASS，无输出。

- [ ] **Step 5: 运行完整测试**

Run: `go test ./... -count=1`

Expected: PASS。

Run: `go test -race ./... -count=1`

Expected: PASS，且无 data race 报告。

- [ ] **Step 6: 提交文档**

```bash
git add config.toml.example README.md README_EN.md
git commit -m "docs: explain model platform rotation"
```

- [ ] **Step 7: 按项目规则准备隔离验收环境**

在 worktree 根目录执行：

```powershell
netstat -ano | findstr :3179
```

Expected: 无输出；若端口已占用，递增到 `:3180`，不得抢占或停止已有进程。

把主工作区 `config.toml` 复制为 worktree 的验收配置，并用显式 UTF-8 只把 `[server].addr` 改为验收端口；不得修改主工作区 `config.toml`。设置：

```powershell
$env:TINYPROXYAPI_HOME = "$env:TEMP\tinyproxyapi\model-platform-round-robin"
```

- [ ] **Step 8: 构建并启动隔离实例**

在普通 PowerShell 中运行 `.\build.cmd`；确认末尾 `icacls` 完整性级别步骤成功。然后以验收端口和独立 `TINYPROXYAPI_HOME` 启动 worktree 产物，确认日志出现 `server listening on <验收端口>`。

不得停止 `:3178` 的日常实例。

- [ ] **Step 9: 用本地 stub 验证轮询顺序**

使用一个只监听 `127.0.0.1:3190` 的临时 HTTP stub（启动前同样用 `netstat -ano | findstr :3190` 确认未占用）：收到 POST 时把 `Authorization` 中 `Bearer ` 后的值写入响应正文。临时配置放在 `%TEMP%`（不得放进仓库），使用三个指向同一 stub、但 `api_key` 分别为 `key-1`、`key-2`、`key-3` 的 platform，模型映射为 `["p1", "p2", "p3"]`。

连续发送四次带合法客户端 Key 的请求，期望响应正文依次为：

```text
key-1
key-2
key-3
key-1
```

再发送一次错误客户端 Key，期望 401；随后正确 Key 的响应仍为 `key-2`，证明鉴权失败没有推进位置。

- [ ] **Step 10: 验证零重试与失败日志**

让 stub 在收到 `Authorization: Bearer key-1` 时返回 500，其他 Key 返回 200。按轮询顺序继续请求直到命中 key-1，确认该响应为 500、没有任何自动改投证据；失败日志包含 `proxy request failed`、模型名、实际 platform 与 `status=500`。下一请求仍按正常轮询位置选择 platform，不补偿也不重试。

- [ ] **Step 11: 检查最终状态并结束验收**

Run: `git status --short`

Expected: 无输出；验收配置、临时 stub 与 `TINYPROXYAPI_HOME` 均不得出现在 Git 状态中。

只停止本步骤启动的 stub 与隔离代理进程；不得停止日常实例。

- [ ] **Step 12: 汇总验证证据**

记录：分支、提交列表、`go test ./...`、`go test -race ./...`、`go vet ./...`、四次轮询响应、401 后位置未推进、500 未改投及失败日志摘要。若任何命令失败，明确报告失败命令与原始输出，不得宣称完成。
