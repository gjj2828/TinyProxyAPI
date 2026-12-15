# Gemini 原生 API 透传实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 让 Gemini 原生客户端按 URL 模型名使用现有平台路由，并以 Gemini 格式获取与 OpenAI 相同的全量模型集合。

**Architecture:** 在 `handler` 内分开处理 Gemini 凭证、本地列表和模型路径。POST 将 URL 提取的模型送入现有代理流程，复用同一份配置快照、轮询、限流和反向代理。列表从 `Matcher.GetModels()` 读取配置，独立于上游。

**Tech Stack:** Windows、Go 1.26.5、`net/http`、`net/http/httputil`、`net/url`、`net/http/httptest`、现有 TOML 加载器。

**Spec:** [已确认的设计](../specs/2026-12-15-gemini-api-design.md)（`docs/superpowers/specs/2026-12-15-gemini-api-design.md`）。执行前一并阅读。

## Global Constraints

- 在现有 `codex/gemini-api` worktree 根目录执行。用 `git status --short --branch` 核对分支。保留既有编码，新增文件 UTF-8 无 BOM。中文注释和文档，英文版 README 同步，英文 Conventional Commits。
- 仅处理 `v1`、`v1beta` 的模型操作 POST 和模型列表 GET。无操作白名单，不新增协议转换、单模型详情、文件、独立任务、Interactions、Live、OAuth 或 Vertex AI 支持。
- `allowed_keys` 保持在所有表之前。每个请求只取一次 matcher。旧协议的鉴权、正文别名和错误格式保持不变。普通日志不得包含查询串或密钥，手动开启的原始请求记录维持现状。
- 测试用本机临时上游及假密钥。不得改动主配置、停止主实例或占用 `:3178`。若另启实例，按 `AGENTS.md` 从 `:3179` 起用 `netstat -ano | findstr :3179` 逐个查空闲端口，显式 UTF-8 复制主配置且只改 `[server].addr`，设 `TINYPROXYAPI_HOME` 为 `%TEMP%\tinyproxyapi\gemini-api`。
- 每项先看见指定失败再实现。仅格式化本次改动的 Go 文件。PowerShell 命令逐行执行，暂存检查预期无输出才提交。

## Review Focus

1. 查询参数名经转义或重复时，凭证仍能完整识别和剥离，其他参数原始字节不变（任务 1）。
2. 同一请求带有效 Bearer 和无效 Gemini 凭证时，列表不得回退到 OpenAI（任务 2）。
3. 名称跨协议重复、仅属于其他协议或含斜杠时，分页汇总仍与 OpenAI 全集一致（任务 2）。
4. 编码后的分隔符及平台别名不得把一次模型调用变成另一个路径（任务 3）。
5. 上游尚未结束时客户端能读到首个 SSE 事件，断开后上游收到取消（任务 4）。

---

## 文件与顺序

| 任务 | 文件与职责 |
|---|---|
| 1 | 新建 `handler/gemini_auth.go`、`handler/gemini_auth_test.go`，负责凭证、查询和本地错误 |
| 2 | 新建 `handler/gemini_models.go`、`handler/gemini_models_test.go`，修改 `handler/proxy.go` 的 GET 分发 |
| 3 | 新建 `handler/gemini_path.go`、`handler/gemini_path_test.go`，负责路径与出站目标 |
| 4 | 修改 `handler/proxy.go` 的 POST 流程、`handler/failurelog.go` 的协议注释，新建 `handler/gemini_proxy_test.go`，同步 `config.toml.example`、`README.md`、`README_EN.md` |

### Task 1: 识别并移除客户端凭证

**接口**　复用 `isAllowedKey(keys []string, key string) bool`。在 `handler/gemini_auth.go` 提供下列包内接口。成功时返回去除凭证的原始查询串和 true，失败时写一次响应。

```go
func hasGeminiCredential(r *http.Request) bool
func authorizeGemini(w http.ResponseWriter, r *http.Request, allowed []string) (rawQuery string, ok bool)
func writeGeminiError(w http.ResponseWriter, code int, message string)
```

- [ ] **1.** 在 `handler/gemini_auth_test.go` 写表驱动测试。白名单仅含 `client-key`，每行独立使用 `httptest.NewRecorder()`。以下为 Go 断言条件，条件为假时用 `t.Fatalf` 输出用例名和实际结果。

```go
// TestGeminiAuthQuery，输入 alt=sse&%6Bey=client-key&x=%2f&x=a+b
hasGeminiCredential(r) && ok && rawQuery == "alt=sse&x=%2f&x=a+b"
// TestGeminiAuthHeader，单个有效 x-goog-api-key，无查询
ok && rawQuery == "" && w.Body.Len() == 0
// TestGeminiAuthReject，重复头、key 与 %6Bey、头与 key=、无效转义分别断言
!ok && w.Code == 400 && body.Error.Status == "INVALID_ARGUMENT"
// 同一测试，缺失、空头、key=、错误值或仅 Bearer
!ok && w.Code == 401 && body.Error.Code == 401 && body.Error.Status == "UNAUTHENTICATED"
```

- [ ] **2.** 运行 `go test ./handler -run '^TestGeminiAuth' -count=1`，预期缺少上述接口。
- [ ] **3.** 实现 `writeGeminiError`，返回 JSON 的 `error.code/status/message`，缺凭证消息为 `missing api key`。400、401、404、500 分别对应 `INVALID_ARGUMENT`、`UNAUTHENTICATED`、`NOT_FOUND`、`INTERNAL`。502 与 503 都用 `UNAVAILABLE`，消息区分上游连接错误和限流器异常。不拼入原始错误、地址或凭证。
- [ ] **4.** 实现两个凭证接口。按头和单独解码的参数名是否存在分流，不能因值为空或损坏而漏判。用 `Header.Values` 和 `url.ParseQuery` 检查重复及错误，先判冲突再查白名单。按 `&` 拆原串，仅移除解码后名称为 `key` 的段，不用 `Values.Encode()` 重排，保持原请求不变。
- [ ] **5.** 重跑步骤 2，预期全部 PASS。
- [ ] **6.** 提交本项文件。

```powershell
git add -- handler/gemini_auth.go handler/gemini_auth_test.go
git diff --cached --check
git commit -m "feat(handler): validate Gemini credentials and preserve query encoding" -- handler/gemini_auth.go handler/gemini_auth_test.go
```

### Task 2: 两种格式共用全量模型集合

**接口**　沿用任务 1 的三个接口和 `(*matcher.Matcher).GetModels() map[string][]string`。新增 `func handleGeminiModels(w http.ResponseWriter, r *http.Request, m *matcher.Matcher)`，在 `handler/proxy.go` 声明 `const protocolGemini = "gemini"`，任务 4 复用。

- [ ] **1.** 在 `handler/gemini_models_test.go` 通过 `h.ServeHTTP` 测试。用现有 `rrConfig` 建配置，分别测空映射、只有通用表、混合表。混合表放入通用 `fast`、Gemini 重名 `fast`、仅 Anthropic 的 `other` 和仅 OpenAI 的 `org/m`，平台别名目标 `real` 不单列。

```go
// TestGeminiModelsDispatch，两个版本分别用 Google 头、?key=client-key
w.Code == 200 && first.Name == "models/fast" && first.DisplayName == "fast"
// /v1/models，合法 Bearer 加无效 Gemini 头或空 key
w.Code == 401 && body.Error.Status == "UNAUTHENTICATED"
// 有效 Bearer 加 ?%6Bey=%zz 不能退回 OpenAI
w.Code == 400 && body.Error.Status == "INVALID_ARGUMENT"
// TestGeminiModelsUnion，去掉一个 models/ 前缀后汇总，OpenAI 的 data[].id 先排序
slices.Equal(names, openAIIDs) && slices.Equal(names, []string{"fast", "org/m", "other"}) // pageSize=1
slices.Equal(genericOnly, []string{"fast"}) // 仅通用表，别名目标 real 不入列表
// 空映射，验证 [] 而非 null
strings.TrimSpace(w.Body.String()) == `{"models":[]}`
// TestGeminiModelsPaging，1001 项，分别省略大小、给 5000、带第二次返回所需的令牌
len(defaultPage.Models) == 50 && len(capped.Models) == 1000 && capped.NextPageToken != ""
len(last.Models) == 1 && last.NextPageToken == "" && limit.acquires == 0 && hits == 0
// pageSize=-1、pageSize=x、pageToken=x、pageToken=1001
w.Code == 400 && body.Error.Status == "INVALID_ARGUMENT"
```

- [ ] **2.** 运行 `go test ./handler -run '^TestGeminiModels' -count=1`，预期 beta 列表返回 404 或 v1 返回旧格式。
- [ ] **3.** 在 `handler/proxy.go` 的既有列表分支前识别 GET。仅 `/v1beta/models` 或带 Gemini 凭证的 `/v1/models` 进入新处理器，设置 `outcome.protocol`，传入一次 `h.currentMatcher()` 后直接返回。其余保留旧分支。
- [ ] **4.** 在 `handler/gemini_models.go` 用同一快照的 `m.GetAllowedKeys()` 鉴权，排序全部键后分页，仅输出 `name`、`displayName` 和需要时的 `nextPageToken`。每页重新读取当前快照。无上游调用、轮询或 RPM 操作。
- [ ] **5.** 实现分页参数校验。令牌采用十进制起始下标，缺省从 0 开始，非空令牌须在现有范围内。大小缺省或 0 取 50，最大 1000，先检查边界再切片。
- [ ] **6.** 运行 `go test ./handler -run 'GeminiModels|ListModels' -count=1`，预期新旧列表全部 PASS。
- [ ] **7.** 提交本项文件。

```powershell
git add -- handler/proxy.go handler/gemini_models.go handler/gemini_models_test.go
git diff --cached --check
git commit -m "feat(handler): serve the full model catalog in Gemini format" -- handler/proxy.go handler/gemini_models.go handler/gemini_models_test.go
```

### Task 3: 解析模型操作并校验出站地址

**接口**　在 `handler/gemini_path.go` 使用现有 `config.Platform`，提供下列类型和函数。第一处 bool 表示路径命中，第二处表示平台与目标模型合法。目标 URL 只含平台前缀，返回的路径单独交给代理拼接。

```go
type geminiEndpoint struct { version, model, action string }
func parseGeminiEndpoint(u *url.URL) (geminiEndpoint, bool)
func validGeminiModel(model string) bool
func geminiTarget(p config.Platform, ep geminiEndpoint) (base *url.URL, path string, ok bool)
```

- [ ] **1.** 在 `handler/gemini_path_test.go` 添加以下表驱动断言。

```go
// TestGeminiPath，/v1beta/models/%66ast:future2；另测 v1 和四种常规操作
ok && ep == (geminiEndpoint{"v1beta", "fast", "future2"})
// TestGeminiPathReject，空模型、.、..、a%2Fb、a%252Fb、a%5Cb、a%3Ab、%00、%20、%23、%3F
!ok // 另测 v2、额外段、缺少操作、编码分隔冒号、额外冒号、2foo、a-b
// TestGeminiTarget，平台 https://relay.example/prefix?tenant=1，fast 映射到 real
ok && base.RequestURI() == "/prefix?tenant=1" && path == "/v1beta/models/real:future2"
// TestGeminiTargetReject，别名 ../bad 或 a:b，相对地址、空主机、ftp、?%6bey=x、?a=%zz
!ok
```

- [ ] **2.** 运行 `go test ./handler -run '^TestGemini(Path|Target)' -count=1`，预期找不到 `parseGeminiEndpoint` 等符号。
- [ ] **3.** 实现路径提取。使用 `u.EscapedPath()` 按字面斜杠与冒号分隔，只解码模型一次。操作名匹配 `^[A-Za-z][A-Za-z0-9]*$`。模型及别名共用 `validGeminiModel`，拒绝空名、单独的点或双点、控制和空白字符，以及 `/ \ : % ? #` 中任一字符。
- [ ] **4.** 实现 `geminiTarget`。取 `p.ModelAliases[ep.model]`，未命中沿用原名。用 `url.Parse` 验证 HTTP(S) 地址和主机，拒绝片段、错误查询及任何 `key` 参数。输出解码后的模型操作路径，保持版本、操作和平台前缀。配置加载器不做跨协议拦截。
- [ ] **5.** 重跑步骤 2，预期全部 PASS。
- [ ] **6.** 提交本项文件。

```powershell
git add -- handler/gemini_path.go handler/gemini_path_test.go
git diff --cached --check
git commit -m "feat(handler): validate Gemini operation paths and platform targets" -- handler/gemini_path.go handler/gemini_path_test.go
```

### Task 4: 接入代理、验证流式请求并交付示例

**接口**　使用任务 1、3 的接口及任务 2 的 `protocolGemini`。修改现有 `func (h *ProxyHandler) ServeHTTP(w http.ResponseWriter, r *http.Request)`，保留 `func (h *ProxyHandler) Update(m *matcher.Matcher)`。不改变对外 Go 接口。

- [ ] **1.** 在 `handler/gemini_proxy_test.go` 用 `httptest.NewServer` 记录实际出站请求。用例涵盖 `generateContent`、`countTokens`、`embedContent`、`future2` 和两个版本，分别使用请求头和查询凭证。正文分别传带嵌套 model 的 JSON 和非 JSON 字节。在有效 Gemini 凭证以外同时带上干扰用的 Bearer 和 x-api-key，核对上游只收到平台凭证。

```go
// TestGeminiProxyForward，/v1beta/models/fast:generateContent?key=client-key&alt=sse
uri == "/relay/v1beta/models/gemini-2.5-flash:generateContent?alt=sse" && bytes.Equal(got, sent)
host == upstreamHost && hdr.Get("x-goog-api-key") == "up-key"
len(hdr.Values("Authorization")) == 0 && len(hdr.Values("x-api-key")) == 0 && len(hdr.Values("x-goog-api-key")) == 1
// TestGeminiProxyRotation，专用 [a,b] 覆盖通用 [c]，先插入 401 和本地列表，再依次发 v1 生成、v1beta 计数、v1 嵌入
slices.Equal(rec.snapshot(), []string{"a", "b", "a"}) // 跨版本，第二次前 Update 同候选、更高 Revision
// 分别移除专用、通用表验证回退，轮到 b 时用 b 自己的别名
genericHit == "c" && defaultHit == "d" && pathB == "/v1beta/models/real-b:countTokens"
// TestGeminiProxyQuota，相同平台各发一个 OpenAI 与 Gemini 请求，limiter.NewRegistry(time.Minute)
count == 2 && queued == 0 // count, queued 来自 reg.Stats("a")，平台 rpm=2
```

- [ ] **2.** 同文件增加失败和流式测试。复用 `fakeLimiter`、`captureLog` 和 `newUpstream`。日志测试串行执行，断言上游与本地错误时分别建独立的配置。用两个真实的本机 HTTP 测试服务器测试 SSE，上游 Flush 后等取消，客户端读完首事件即关闭响应体，用通道同步并设 3 秒超时，清理时保证释放上游。

```go
// TestGeminiProxyLocalError，错误方法、未知路径、缺路由、缺平台 404；凭证 400/401；非法别名或平台 URL 携带 key 500
w.Code == want && limit.acquires == 0 && hits == 0
// 同一带 key 的平台仍可供旧协议使用；配置可加载，Update 后亦只限制 Gemini
openAI.Code == 200 && gemini.Code == 500
// TestGeminiProxyFailure，另测限流器异常 503、关闭的监听器 502，均为本地 Gemini JSON
body.Error.Code == w.Code && body.Error.Status == wantStatus
// 上游 429、500，原始正文透传，一次请求仅命中 a
w.Code == upstreamCode && bytes.Equal(w.Body.Bytes(), upstreamBody) && rec.count("b") == 0
// TestGeminiProxyLog，断言原始路径、客户端模型、协议、平台和状态，检查普通日志与本地错误
strings.Contains(line, "protocol=gemini endpoint=/v1/models/fast:countTokens model=fast platform=a status=500")
!strings.Contains(line+localBody, "client-key") && !strings.Contains(line+localBody, "up-key")
!strings.Contains(line+localBody, "relay.example") && !strings.Contains(line, "?") // 非法平台地址用 https://relay.example?key=up-key
// TestGeminiProxyStream，streamGenerateContent?alt=sse，上游 Content-Type 为 text/event-stream
firstEvent == "data: 1\n\n" && upstreamCanceled
```

- [ ] **3.** 运行 `go test ./handler -run '^TestGeminiProxy' -count=1`，预期合法 POST 仍返回 404。测试遇到意外状态立即报告，避免等待不存在的上游请求。
- [ ] **4.** 在 `handler/proxy.go` 先保留列表分发，POST 才识别动态路径。命中后从 `ep.model` 取模型，跳过正文读取和 JSON 解析。旧端点继续取顶层 model。将两者汇入同一 `m.Match(protocol, model)`，保留原始路径和客户端模型到 `requestOutcome`，同步 `handler/failurelog.go` 注释。
- [ ] **5.** 在既有鉴权位置分协议校验，先通过白名单再调用 `h.rotator.Next`。沿用协议、来源、客户端模型三元组和 `route.Revision`。查到平台后、申请 RPM 前调用 `geminiTarget`，失败返回 500。正文别名分支限于旧协议，保留原有限流、排队取消和零重试逻辑。
- [ ] **6.** 在现有反向代理的 Director 调用原 Director 之前，仅为 Gemini 设置出站 `URL.Path`、清空旧 `RawPath` 并替换 `RawQuery`。由原 Director 合并前缀和平台查询一次。设置目标 Host，清除三种客户端鉴权头后只写 `x-goog-api-key`，旧协议沿用原逻辑。保留请求上下文、`statusWriter.Unwrap` 和流式刷新。
- [ ] **7.** 对已识别的 Gemini 请求用任务 1 的错误函数处理本地失败和代理连接错误。普通日志只保留不含凭证的诊断，配置错误不附原始地址。上游 HTTP 错误和正文直接返回。未知路径或方法保持 404。
- [ ] **8.** 运行 `go test ./handler -run '^TestGeminiProxy' -count=1`，预期全部 PASS。
- [ ] **9.** 运行 `go test ./handler ./matcher ./limiter ./routing ./requestlog -count=1`，预期各包为 ok。
- [ ] **10.** 更新 `config.toml.example`，在相应表下增加注释示例，展示 `google` 平台、`fast` 的通用映射与可选 `[models.gemini]` 覆盖。保留默认启用项。`main.go` 已通过 `//go:embed config.toml.example` 嵌入同一文件。
- [ ] **11.** 同步 `README.md`、`README_EN.md` 的协议范围、列表、别名和调用示例。给出普通调用与 SSE 命令，说明两种鉴权互斥、全量分页不保证上游能力、嵌套模型名不改写、任意操作由上游判断、原始请求日志含密钥。核对两版均无仅支持三种协议或六个端点的旧描述。
- [ ] **12.** 运行 `go test ./... -count=1`，预期所有包为 ok 或无测试文件，含 `TestExampleConfigParses`。
- [ ] **13.** 在当前 worktree 运行 `.\build.cmd`，预期退出码 0 且出现 `Integrity level reset to Medium` 与 `Build successful: TinyProxyAPI.exe`。保留 `icacls`、警告和构建入口，不提交 exe。
- [ ] **14.** 提交并用 `git status --short --branch` 核对只留下预期变更。

```powershell
$files = @('handler/proxy.go','handler/failurelog.go','handler/gemini_proxy_test.go','config.toml.example','README.md','README_EN.md')
git add -- $files
git diff --cached --check
git commit -m "feat(handler): forward native Gemini model operations" -- $files
```
