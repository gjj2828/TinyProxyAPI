# 请求记录到文件 实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use subagent-driven-development (recommended) or executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 给托盘菜单加一个默认关闭的「记录请求到文件」开关，开启后把 TinyProxyAPI 收到的所有客户端请求（Header + 原始 Body 字节）追加写入 `~/.tinyproxyapi/logs/requests.log`。

**Architecture:** 新增独立包 `requestlog`，只负责「开关状态 + 文件生命周期 + 记录格式化 + HTTP 中间件」，不认识 GUI。`tray` 包只负责新增一个可勾选菜单项与第三个勾选状态；`main` 包负责编排：创建 recorder → 常驻包在代理 handler 外层 → 托盘回调接到开关 → 退出时关闭文件。文件写入复用现有 `logfile.Writer`（`maxBytes=0` 即不轮转），目录解析复用 `logfile.DefaultDir()`（自动继承 `TINYPROXYAPI_HOME`）。

**Tech Stack:** Go 1.26.5（新增代码只用标准库）、Windows `lxn/walk`（托盘菜单项）。

**Spec:** `docs/superpowers/specs/2026-11-07-request-logging-design.md`（本计划逐条实现该设计；实施中若发现设计与实现冲突，先改设计再改代码）

## Global Constraints

- 平台：仅 Windows。Go 1.26.5。
- **不新增任何第三方依赖**：只用标准库、`github.com/lxn/walk`、`github.com/lxn/win`。
- 注释与文档用中文；commit message 用 Conventional Commits 英文（`feat` / `fix` / `test` / `docs` / `chore`）。
- **不新增 `config.toml` 配置项**，**不写 `state.json`**：开关状态仅存在于本次进程内，程序每次启动都是关闭状态。
- 请求日志路径固定为 `<logfile.DefaultDir()>/requests.log`，即默认 `~/.tinyproxyapi/logs/requests.log`；目录解析必须复用 `logfile.DefaultDir()`，从而继承 `TINYPROXYAPI_HOME` 与既有降级链。
- 请求日志**始终只写一个文件**：追加写入，不轮转、不备份、不自动清理；程序重启后继续追加旧内容。
- **Body 原始字节必须原样写入**：不 JSON 格式化、不截断、不脱敏；`Authorization` / `Cookie` / `x-api-key` 等敏感字段也原样保留。
- **只记录入站请求**：不记录响应内容，不记录发往上游的出站请求。
- **记录范围是所有收到的 HTTP 请求**：包括 `GET /v1/models`、未知路径（404）、非法 Body（400）、鉴权失败（401）与正常转发。
- 记录链路的任何失败**只能降级告警**，绝不能让请求失败、不能让程序退出、不能让托盘消失。
- `requestlog` 包不认识 GUI / 托盘 / 配置；`tray` 包不认识文件；`main` 包负责编排。
- 中间件**常驻**在代理 handler 外层（不随开关切换 handler）。开关关闭时每请求只做一次 `atomic.Bool` 原子读，随后立即交给原有 handler：不读 Body、不分配缓冲、不写文件。
- 单条记录必须**一次写入**（整块 `[]byte` 一次 `Write`），保证并发请求的记录块不交错。
- 新特性开发与验收一律在 worktree 中进行（`.worktrees/request-logging`），不影响日常在用的主实例；验收端口从 `:3179` 起，`TINYPROXYAPI_HOME` 隔离 state 与日志。
- 提交粒度：每个 Task 结束至少一次 `git commit`；commit 只包含本 Task 的文件。

## Review Focus

以下几类输入/状况规格书没有逐条钉死，但最容易在真实使用中咬人。每一类都已在下方对应 Task 中配了测试，**实现时不得删改这些断言的语义**。

1. **请求体读取出错**（连接中断、chunked 截断）→ 下游 handler 必须看到**同一个错误**（不能被改写成「读到了截断内容」），记录里要有已读到的部分字节并标注错误。（Task 2）
2. **并发请求同时到达** → 每条记录块必须完整连续，不能互相穿插半个 Header 或半个 Body。（Task 1）
3. **超大请求体**（例如 8MB 的 Base64 图片）→ 必须完整记录、不截断；字节数标记与实际写入长度一致。（Task 1 + Task 2）
4. **开关在某个请求处理途中被关闭** → 该请求要么完整写入、要么完全不写，**不能留下半截记录**；此后到达的请求不再产生记录。（Task 1）
5. **请求日志文件打不开或写入失败**（目录不可写、磁盘满）→ 代理必须继续正常工作；菜单勾选状态必须与实际状态一致；失败提示只能落到日志窗口，不能走 `log` 包（会死锁）。（Task 1 + Task 3）
6. **Header 里出现多值头、特殊字符、非常规大小写** → 原样保留每一个值，不合并、不转义。（Task 1）
7. **Body 为空 / GET 请求没有 Body** → 仍然写出完整的记录块（`----- BODY (0 bytes) -----`），结构与有 Body 的请求一致。（Task 1）

---

## File Structure

| 文件 | 责任 |
|---|---|
| `requestlog/requestlog.go`（新建） | `Recorder`：开关状态（`atomic.Bool`）、文件生命周期（复用 `logfile.Writer`）、记录格式化（`buildRecord`） |
| `requestlog/requestlog_test.go`（新建） | `Recorder` 的开关、追加、格式、原始字节、并发、失败路径单测 |
| `requestlog/middleware.go`（新建） | HTTP 中间件：读取请求体 → 记录 → 用回放体恢复请求流 |
| `requestlog/middleware_test.go`（新建） | 中间件单测：Body 恢复、读取错误传播、全量请求记录、关闭态不读 Body |
| `tray/tray.go`（修改） | 新增可勾选菜单项「记录请求到文件」与第三个勾选状态 |
| `tray/tray_requestlog_test.go`（新建） | 菜单项文本/可勾选属性、`SyncMenuState` 第三个勾选框的单测 |
| `main.go`（修改） | 创建 recorder、常驻包装 handler、托盘回调、退出时关闭、所有 `SyncMenuState` 调用点补第三个参数 |
| `main_requestlog_test.go`（新建） | `main` 层开关编排的单测（成功开启/关闭、打开失败保持关闭） |
| `README.md` / `README_EN.md`（修改） | 新增「请求调试记录」说明；特性列表补一条 |

---

### Task 0: 准备 worktree 与文档基线

**Files:**
- Create（worktree 内）: `docs/superpowers/specs/2026-11-07-request-logging-design.md`
- Create（worktree 内）: `docs/superpowers/plans/2026-11-07-request-logging.md`

**Interfaces:**
- Consumes: 无
- Produces: 一个干净的 worktree 分支，其中包含本设计与本计划两份文档

- [ ] **Step 1: 用 `using-git-worktrees` 技能创建 worktree**

在仓库根目录调用 `using-git-worktrees` 技能，worktree 路径固定为 `D:\Documents\Projects\TinyProxyAPI\.worktrees\request-logging`，分支名 `feature/request-logging`。

- [ ] **Step 2: 把两份文档复制进 worktree**

主工作区里有两份**未跟踪**的新文档（设计与计划），worktree 从 HEAD 检出，不含这两个文件。执行：

```powershell
$repo = 'D:\Documents\Projects\TinyProxyAPI'
$wt = "$repo\.worktrees\request-logging"
Copy-Item "$repo\docs\superpowers\specs\2026-11-07-request-logging-design.md" "$wt\docs\superpowers\specs\2026-11-07-request-logging-design.md"
Copy-Item "$repo\docs\superpowers\plans\2026-11-07-request-logging.md" "$wt\docs\superpowers\plans\2026-11-07-request-logging.md"
```

- [ ] **Step 3: 在 worktree 里提交文档**

```bash
git add docs/superpowers/specs/2026-11-07-request-logging-design.md docs/superpowers/plans/2026-11-07-request-logging.md
git commit -m "docs: add request logging design and implementation plan"
```

---

### Task 1: `requestlog` 包 —— 开关、文件生命周期与记录格式

**Files:**
- Create: `requestlog/requestlog.go`
- Test: `requestlog/requestlog_test.go`

**Interfaces:**
- Consumes: `logfile.DefaultDir() (string, error)`、`logfile.New(path string, maxBytes int64, keep int) (*logfile.Writer, error)`、`(*logfile.Writer).Write(p []byte) (int, error)`、`(*logfile.Writer).Close() error`
- Produces（后续 Task 依赖，签名必须一字不差）：
  - `func DefaultPath() (string, error)` —— `<logfile.DefaultDir()>/requests.log`
  - `type Recorder struct`（字段不导出）
  - `func New(path string, onError func(error)) *Recorder`
  - `func (r *Recorder) SetEnabled(enabled bool) error`
  - `func (r *Recorder) Enabled() bool`
  - `func (r *Recorder) Close() error`
  - `func (r *Recorder) record(req *http.Request, body []byte, readErr error) error`（不导出，Task 2 在同包内使用）
  - `func buildRecord(req *http.Request, body []byte, readErr error, now time.Time) []byte`（不导出，供测试固定时间戳）
  - 包内私有接口 `type writeCloser interface { Write(p []byte) (int, error); Close() error }` —— `logfile.Writer` 天然满足它；`Recorder.writer` 字段用这个接口类型，便于测试注入「写失败的假写入器」
  - 包内私有类型 `failingWriter`（**只出现在测试文件里**）：`Write` 恒返回指定错误、`Close` 返回 nil，用于验证写入失败路径

**决定与算法（实现者不需要再猜的部分）：**

- `DefaultPath()`：`dir, err := logfile.DefaultDir()`；出错直接返回错误；否则 `filepath.Join(dir, "requests.log")`。
- `New(path, onError)`：只保存参数，**不打开文件**（打开发生在 `SetEnabled(true)`，这样「文件打不开」能当场反馈给用户）。`onError` 为 nil 时所有错误只被丢弃、不上报。
- `Recorder` 字段：
  - `enabled atomic.Bool` —— 开关标志，每请求只做一次原子读；
  - `mu sync.Mutex` —— 保护 `writer` 与写操作；
  - `path string`、`writer writeCloser`、`onError func(error)`。
- `SetEnabled(true)`：
  - 已开启则直接返回 nil（幂等）；
  - `path` 为空字符串时返回错误 `errors.New("requestlog: 请求日志路径不可用")`；
  - 用 `logfile.New(r.path, 0, 1)` 打开（`maxBytes = 0` 表示**不按体积轮转**，`keep = 1` 表示只有当前文件、没有备份）；打开失败返回错误，**状态保持关闭**（`enabled` 仍为 false，`writer` 仍为 nil）；
  - 成功后在 `mu` 保护下赋值 `r.writer = w`，再 `r.enabled.Store(true)`。
- `SetEnabled(false)`：
  - 在 `mu` 保护下取出并清空 `r.writer`，`r.enabled.Store(false)`（**即使 Close 失败也必须置为关闭**，否则后续写入会一直失败）；
  - 关闭当前文件并返回其错误；已经关闭时返回 nil（幂等）。
- `Enabled()`：`return r.enabled.Load()`。
- `Close()`：等价于 `SetEnabled(false)`，幂等。退出时调用它，保证句柄释放、尾部内容落盘。
- `record(req, body, readErr)`：
  1. `data := buildRecord(req, body, readErr, time.Now())`；
  2. 进入 `mu`，**若 `!r.enabled.Load() || r.writer == nil` 则直接返回 nil**（开关在请求途中被关闭时不写半截记录）；
  3. `_, err := r.writer.Write(data)` —— **整块记录一次写入**，`logfile.Writer` 内部有互斥量，多个并发请求的记录块不会交错；
  4. 返回写入错误（错误上报由调用方 `Middleware` 负责，`record` 内部不调用 `onError`，避免在持锁时回调）。
- `buildRecord(req, body, readErr, now)` —— 记录块的**精确字节**如下（行分隔一律 CRLF）：

```text
===== TinyProxyAPI request 2026-11-07 08:40:12.123 =====\r\n
POST /v1/chat/completions?x=1 HTTP/1.1\r\n
Host: 127.0.0.1:3178\r\n
Content-Length: 23\r\n          ← 仅当 req.ContentLength > 0
Transfer-Encoding: chunked\r\n  ← 仅当 len(req.TransferEncoding) > 0
X-TinyProxyAPI-Body-Read-Error: boom\r\n  ← 仅当 readErr != nil
<其余请求头，按字典序，每行一个>\r\n
\r\n                            ← 请求头与 Body 之间空一行
----- BODY (23 bytes) -----\r\n
<body 原始字节，不插入任何字符>\r\n
----- END BODY -----\r\n
\r\n                            ← 记录块之间空一行
```

  - 第一行格式串固定为 `"===== TinyProxyAPI request " + now.Format("2006-01-02 15:04:05.000") + " ====="`。
  - 请求行：`req.Method` + `" "` + `req.RequestURI`（为空时退回 `req.URL.RequestURI()`）+ `" "` + `req.Proto`。
  - `Host:` 行取 `req.Host`（Go 已把 Host 从 Header 映射里剥离）。
  - `Content-Length:` 行只在 `req.ContentLength > 0` 时写，值取 `req.ContentLength`（客户端声明的长度）。
  - `Transfer-Encoding:` 行只在 `len(req.TransferEncoding) > 0` 时写，值用 `strings.Join(req.TransferEncoding, ", ")`。
  - `X-TinyProxyAPI-Body-Read-Error:` 行只在 `readErr != nil` 时写，值取 `readErr.Error()`；这是一个**合成的标记行**，不是客户端发送的头。
  - 其余请求头：先 `req.Header.Clone()` 再 `Del("Host")`（防御性去重），然后用 `hdr.Write(&buf)` 输出 —— `Header.Write` 按 key 字典序、每个值一行，格式为 `Name: value\r\n`。
  - 请求头之后写一个空行 `\r\n`。
  - Body 标记行固定为 `"----- BODY (" + strconv.Itoa(len(body)) + " bytes) -----"`；**字节数取 `len(body)`（实际写入长度）**。
  - **Body 原始字节紧跟标记行写入，中间不插入任何字符**；随后固定写 `\r\n----- END BODY -----\r\n\r\n`（Body 之后补的 `\r\n` 是分隔符，不属于 Body；Body 是否以换行结尾不影响这一点，精确还原请用标记里的字节数）。
  - `now` 由调用方传入，便于测试固定时间戳。

- [ ] **Step 1: 写失败的测试**

在 `requestlog/requestlog_test.go` 写以下测试（先只写测试，暂不写实现）。文件顶部注释说明：本包只管文件与请求内容，不认识 GUI。

```go
package requestlog

import (
	"bytes"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// TestDefaultPathUsesRequestsLogName 断言默认文件名与目录来源。
func TestDefaultPathUsesRequestsLogName(t *testing.T) {
	home := t.TempDir()
	t.Setenv("TINYPROXYAPI_HOME", home)
	got, err := DefaultPath()
	if err != nil {
		t.Fatalf("DefaultPath 返回错误: %v", err)
	}
	want := filepath.Join(home, ".tinyproxyapi", "logs", "requests.log")
	if got != want {
		t.Errorf("DefaultPath = %q, want %q", got, want)
	}
}

// TestBuildRecordExactFormat 锁定记录块的精确字节（Review Focus 6、7）。
func TestBuildRecordExactFormat(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions?x=1", strings.NewReader(""))
	req.Host = "127.0.0.1:3178"
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer sk-xxx")

	body := []byte(`{"model":"gpt-4o-mini"}`)
	got := string(buildRecord(req, body, nil, time.Date(2026, 11, 7, 8, 40, 12, 123000000, time.Local)))

	want := "===== TinyProxyAPI request 2026-11-07 08:40:12.123 =====\r\n" +
		"POST /v1/chat/completions?x=1 HTTP/1.1\r\n" +
		"Host: 127.0.0.1:3178\r\n" +
		"Authorization: Bearer sk-xxx\r\n" +
		"Content-Type: application/json\r\n" +
		"\r\n" +
		"----- BODY (23 bytes) -----\r\n" +
		`{"model":"gpt-4o-mini"}` +
		"\r\n----- END BODY -----\r\n\r\n"
	if got != want {
		t.Errorf("buildRecord 输出与规格不符\n期望:\n%q\n实际:\n%q", want, got)
	}
}

// TestBuildRecordAddsContentLengthAndTransferEncoding 断言两个补全头（Review Focus 6）。
func TestBuildRecordAddsContentLengthAndTransferEncoding(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	req.Host = "127.0.0.1:3178"
	req.ContentLength = 23
	req.TransferEncoding = []string{"chunked"}

	got := string(buildRecord(req, []byte("abc"), nil, time.Date(2026, 11, 7, 8, 40, 12, 0, time.Local)))
	if !strings.Contains(got, "Content-Length: 23\r\n") {
		t.Errorf("应补出 Content-Length 行，实际:\n%q", got)
	}
	if !strings.Contains(got, "Transfer-Encoding: chunked\r\n") {
		t.Errorf("应补出 Transfer-Encoding 行，实际:\n%q", got)
	}
	// 补全的头必须排在 Host 之后、其余请求头之前
	if strings.Index(got, "Host:") > strings.Index(got, "Content-Length:") {
		t.Errorf("Content-Length 应排在 Host 之后，实际:\n%q", got)
	}
	if strings.Index(got, "Transfer-Encoding:") < strings.Index(got, "Content-Length:") {
		t.Errorf("Transfer-Encoding 应排在 Content-Length 之后，实际:\n%q", got)
	}
}

// TestBuildRecordMarksBodyReadError 断言读包错误的标记行（Review Focus 1）。
func TestBuildRecordMarksBodyReadError(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	req.Host = "127.0.0.1:3178"
	got := string(buildRecord(req, []byte("partial"), errors.New("boom"), time.Date(2026, 11, 7, 8, 40, 12, 0, time.Local)))
	if !strings.Contains(got, "X-TinyProxyAPI-Body-Read-Error: boom\r\n") {
		t.Errorf("应写出读取错误标记行，实际:\n%q", got)
	}
	if !strings.Contains(got, "----- BODY (7 bytes) -----\r\npartial\r\n") {
		t.Errorf("应原样写出已读到的部分字节，实际:\n%q", got)
	}
}

// TestBuildRecordKeepsRawBodyBytes 断言 Body 字节不被规范化（Review Focus 3）。
func TestBuildRecordKeepsRawBodyBytes(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	req.Host = "h"
	raw := []byte("a\r\nb\n\xff\xfe") // 含 CRLF、LF 与非法 UTF-8
	got := buildRecord(req, raw, nil, time.Date(2026, 11, 7, 8, 40, 12, 0, time.Local))
	if !bytes.Contains(got, raw) {
		t.Errorf("Body 原始字节必须原样出现，实际:\n%q", got)
	}
	if !strings.Contains(string(got), "----- BODY (7 bytes) -----") {
		t.Errorf("字节数标记应等于原始长度，实际:\n%q", got)
	}
}

// TestBuildRecordKeepsMultiValueHeaders 断言多值头逐值保留、不合并（Review Focus 6）。
func TestBuildRecordKeepsMultiValueHeaders(t *testing.T) {
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	req.Host = "h"
	req.Header.Add("X-Trace", "first")
	req.Header.Add("X-Trace", "second")

	got := string(buildRecord(req, nil, nil, time.Date(2026, 11, 7, 8, 40, 12, 0, time.Local)))
	if !strings.Contains(got, "X-Trace: first\r\n") || !strings.Contains(got, "X-Trace: second\r\n") {
		t.Errorf("多值头的每个值都应单独成行，实际:\n%q", got)
	}
}

// TestRecordAppendsAcrossRecorders 断言追加语义与跨「重启」续写（Review Focus 4）。
func TestRecordAppendsAcrossRecorders(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "requests.log")

	rec := New(path, nil)
	if err := rec.SetEnabled(true); err != nil {
		t.Fatalf("SetEnabled(true) 失败: %v", err)
	}
	if !rec.Enabled() {
		t.Fatal("开启后 Enabled 应为 true")
	}
	req := httptest.NewRequest(http.MethodGet, "/v1/models", strings.NewReader(""))
	req.Host = "h"
	if err := rec.record(req, nil, nil); err != nil {
		t.Fatalf("record 失败: %v", err)
	}
	if err := rec.Close(); err != nil {
		t.Fatalf("Close 失败: %v", err)
	}

	// 第二次运行（新的 Recorder，同一个文件）必须继续追加，而不是覆盖
	rec2 := New(path, nil)
	if err := rec2.SetEnabled(true); err != nil {
		t.Fatalf("第二次 SetEnabled(true) 失败: %v", err)
	}
	if err := rec2.record(req, nil, nil); err != nil {
		t.Fatalf("第二次 record 失败: %v", err)
	}
	_ = rec2.Close()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("读取请求日志失败: %v", err)
	}
	if n := strings.Count(string(data), "===== TinyProxyAPI request "); n != 2 {
		t.Errorf("文件里应有两段记录，实际 %d 段:\n%s", n, data)
	}
}

// TestRecordSkippedWhenDisabled 断言关闭状态下不写文件（Review Focus 4）。
func TestRecordSkippedWhenDisabled(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "requests.log")
	rec := New(path, nil)
	req := httptest.NewRequest(http.MethodGet, "/v1/models", strings.NewReader(""))
	req.Host = "h"
	if err := rec.record(req, []byte("x"), nil); err != nil {
		t.Fatalf("关闭状态下 record 不应报错: %v", err)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("关闭状态下不应创建文件")
	}
}

// TestSetEnabledFailureKeepsDisabled 断言打不开文件时状态不变（Review Focus 5）。
func TestSetEnabledFailureKeepsDisabled(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	rec := New(filepath.Join(blocker, "requests.log"), nil)
	if err := rec.SetEnabled(true); err == nil {
		t.Fatal("目录不可用时 SetEnabled(true) 应返回错误")
	}
	if rec.Enabled() {
		t.Error("打开失败后必须保持关闭状态")
	}
}

// TestSetEnabledEmptyPath 断言路径不可用时给出明确错误。
func TestSetEnabledEmptyPath(t *testing.T) {
	rec := New("", nil)
	if err := rec.SetEnabled(true); err == nil {
		t.Fatal("路径为空时 SetEnabled(true) 应返回错误")
	}
	if rec.Enabled() {
		t.Error("路径为空时必须保持关闭状态")
	}
}

// TestRecordReportsWriteError 断言写入失败被如实返回（Review Focus 5）。
func TestRecordReportsWriteError(t *testing.T) {
	rec := New("x", nil)
	rec.writer = &failingWriter{err: errors.New("disk full")}
	rec.enabled.Store(true)
	req := httptest.NewRequest(http.MethodGet, "/v1/models", strings.NewReader(""))
	req.Host = "h"
	err := rec.record(req, nil, nil)
	if err == nil {
		t.Fatal("写入失败时 record 应返回错误")
	}
	if !strings.Contains(err.Error(), "disk full") {
		t.Errorf("错误信息应包含底层原因，实际: %v", err)
	}
}

// failingWriter 是一个「写入必失败」的假写入器。
type failingWriter struct{ err error }

func (w *failingWriter) Write(p []byte) (int, error) { return 0, w.err }
func (w *failingWriter) Close() error                { return nil }

// TestConcurrentRecordsDoNotInterleave 断言并发记录块不交错（Review Focus 2）。
func TestConcurrentRecordsDoNotInterleave(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "requests.log")
	rec := New(path, nil)
	if err := rec.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	defer rec.Close()

	const n = 20
	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			payload := []byte(fmt.Sprintf("payload-%02d", i))
			req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
			req.Host = "h"
			if err := rec.record(req, payload, nil); err != nil {
				t.Errorf("record 失败: %v", err)
			}
		}(i)
	}
	wg.Wait()

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	content := string(data)
	if got := strings.Count(content, "===== TinyProxyAPI request "); got != n {
		t.Errorf("应写入 %d 段记录，实际 %d 段", n, got)
	}
	if got := strings.Count(content, "----- END BODY -----"); got != n {
		t.Errorf("应写入 %d 个记录块结束标记，实际 %d 个（记录可能交错）", n, got)
	}
	for i := 0; i < n; i++ {
		payload := fmt.Sprintf("payload-%02d", i)
		if !strings.Contains(content, "----- BODY (10 bytes) -----\r\n"+payload+"\r\n----- END BODY -----") {
			t.Errorf("记录块 %s 被破坏或交错", payload)
		}
	}
}
```

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test ./requestlog/...`
Expected: FAIL —— 编译错误 `undefined: DefaultPath`、`undefined: buildRecord` 等。

- [ ] **Step 3: 实现 `requestlog/requestlog.go`**

按上面「决定与算法」实现全部导出与不导出符号。文件顶部注释写明三件事：① 本包不认识 GUI，只管请求记录与文件；② 记录的是**入站**请求，不记录响应与出站请求；③ Body 原样写入，不格式化、不截断、不脱敏。

实现要点提醒：
- `buildRecord` 用 `bytes.Buffer` 拼装，`Header.Write` 的返回值忽略即可（`bytes.Buffer` 不会返回错误）。
- `record` 在 `mu` 内做「是否开启 + 是否写入」两步判断，避免开关切换时写出半截记录。
- 不要在 `record` / `SetEnabled` 内部调用 `onError`：回调由 `Middleware` 在不持锁时触发（Task 2）。

- [ ] **Step 4: 运行测试，确认通过**

Run: `go test ./requestlog/...`
Expected: PASS —— 全部用例通过。

- [ ] **Step 5: 提交**

```bash
git add requestlog/requestlog.go requestlog/requestlog_test.go
git commit -m "feat: add request log recorder with raw body capture"
```

---

### Task 2: `requestlog` 中间件 —— 读取/恢复请求体与全量记录

**Files:**
- Create: `requestlog/middleware.go`
- Test: `requestlog/middleware_test.go`

**Interfaces:**
- Consumes: Task 1 的 `Recorder`、`buildRecord`（同包内直接调用）
- Produces:
  - `func (r *Recorder) Middleware(next http.Handler) http.Handler` —— 常驻中间件；开关关闭时只做一次 `atomic.Bool` 读并立即放行
  - `func (r *Recorder) reportError(err error)`（不导出）—— 在**不持 `mu`** 的情况下调用 `onError`
  - 包内私有类型 `replayBody`（`*bytes.Reader` + 一个待回放的错误）

**决定与算法（实现者不需要再猜的部分）：**

- `Middleware(next)` 返回一个 `http.HandlerFunc`：
  1. `if !r.enabled.Load() { next.ServeHTTP(w, req); return }` —— 关闭态：不读 Body、不分配缓冲、不写文件；
  2. `body, readErr := readRequestBody(req)`；
  3. `req.Body = newReplayBody(body, readErr)` —— 用回放体替换，下游 handler 读到的内容与原始请求**完全一致**；
  4. `if err := r.record(req, body, readErr); err != nil { r.reportError(err) }` —— 写入失败只上报，不影响请求；
  5. `next.ServeHTTP(w, req)`。
- `readRequestBody(req)`：
  - `req.Body == nil` 时返回 `(nil, nil)`；
  - 否则 `io.ReadAll(req.Body)`；
  - **不调用原 body 的 `Close()`**：`net/http` 服务器在 handler 返回后自行关闭它（`server.go` 的 `w.reqBody`），提前关闭只会引入多余的 `ErrBodyReadAfterClose` 噪音。
- `newReplayBody(body []byte, readErr error)` —— 回放体：
  - 结构：`*bytes.Reader` + 一个待回放的错误；
  - `Read(p)`：还有剩余字节时返回 `bytes.Reader.Read` 的结果；字节读完后，若存在待回放错误，**返回该错误一次**并清空；否则返回 `io.EOF`；
  - `Close()`：返回 nil。
  - 语义保证：下游 `io.ReadAll(r.Body)` 得到的字节与原始 Body 一致；若原始读取出错，下游拿到的**也是同一个错误**（Review Focus 1）。
- `reportError(err)`：`onError != nil` 时调用 `onError(err)`；**必须在不持 `mu` 的情况下调用**。

- [ ] **Step 1: 写失败的测试**

在 `requestlog/middleware_test.go` 写以下测试（同包，`failingWriter` 已定义在 Task 1 的 `requestlog/requestlog_test.go` 中，直接复用，不要重复定义）：

```go
package requestlog

import (
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// errBody 是一个「先吐出部分字节、再报错」的请求体，用来模拟读包中断。
type errBody struct {
	data []byte
	err  error
	done bool
}

func (b *errBody) Read(p []byte) (int, error) {
	if !b.done {
		b.done = true
		n := copy(p, b.data)
		return n, nil
	}
	return 0, b.err
}

func (b *errBody) Close() error { return nil }

// TestMiddlewareRestoresBodyForDownstream 断言下游读到的 Body 与原始一致（Review Focus 1）。
func TestMiddlewareRestoresBodyForDownstream(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "requests.log")
	rec := New(path, nil)
	if err := rec.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	defer rec.Close()

	original := `{"model":"gpt-4o-mini","messages":[{"role":"user","content":"你好"}]}`
	var seen string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("下游读取 Body 出错: %v", err)
		}
		seen = string(b)
		w.WriteHeader(http.StatusOK)
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(original))
	req.Host = "127.0.0.1:3178"
	rec.Middleware(next).ServeHTTP(httptest.NewRecorder(), req)

	if seen != original {
		t.Errorf("下游读到的 Body 与原始不一致\n期望: %q\n实际: %q", original, seen)
	}
	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), original) {
		t.Errorf("记录文件里应包含原始 Body，实际:\n%s", data)
	}
}

// TestMiddlewarePropagatesBodyReadError 断言读包错误原样传给下游（Review Focus 1）。
func TestMiddlewarePropagatesBodyReadError(t *testing.T) {
	dir := t.TempDir()
	rec := New(filepath.Join(dir, "requests.log"), nil)
	if err := rec.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	defer rec.Close()

	readErr := errors.New("boom")
	var seenErr error
	var seenBytes []byte
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenBytes, seenErr = io.ReadAll(r.Body)
	})

	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(""))
	req.Body = &errBody{data: []byte("partial"), err: readErr}

	rec.Middleware(next).ServeHTTP(httptest.NewRecorder(), req)

	if !errors.Is(seenErr, readErr) {
		t.Errorf("下游应收到同一个读取错误，实际: %v", seenErr)
	}
	if string(seenBytes) != "partial" {
		t.Errorf("下游应收到已读到的部分字节，实际: %q", seenBytes)
	}
}

// TestMiddlewareRecordsUnknownPath 断言未知路径也会被记录（Review Focus 7）。
func TestMiddlewareRecordsUnknownPath(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "requests.log")
	rec := New(path, nil)
	if err := rec.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	defer rec.Close()

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.NotFound(w, r)
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/unknown", strings.NewReader(`{"a":1}`))
	req.Host = "127.0.0.1:3178"
	rec.Middleware(next).ServeHTTP(httptest.NewRecorder(), req)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "POST /v1/unknown HTTP/1.1") {
		t.Errorf("未知路径也应被记录，实际:\n%s", data)
	}
	if !strings.Contains(string(data), "----- BODY (7 bytes) -----") {
		t.Errorf("应记录请求体，实际:\n%s", data)
	}
}

// TestMiddlewareDisabledDoesNotReadBody 断言关闭态不读 Body、不写文件（Review Focus 4）。
func TestMiddlewareDisabledDoesNotReadBody(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "requests.log")
	rec := New(path, nil) // 未开启

	var seen string
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		seen = string(b)
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader("hello"))
	req.Host = "h"
	rec.Middleware(next).ServeHTTP(httptest.NewRecorder(), req)

	if seen != "hello" {
		t.Errorf("关闭状态下下游仍应读到完整 Body，实际: %q", seen)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Errorf("关闭状态下不应创建请求日志文件")
	}
}

// TestMiddlewareRecordsEmptyBody 断言空 Body 也写出完整记录块（Review Focus 7）。
func TestMiddlewareRecordsEmptyBody(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "requests.log")
	rec := New(path, nil)
	if err := rec.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	defer rec.Close()

	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {})
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Host = "h"
	rec.Middleware(next).ServeHTTP(httptest.NewRecorder(), req)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "----- BODY (0 bytes) -----") {
		t.Errorf("空 Body 也应写出 BODY 标记，实际:\n%s", data)
	}
}

// TestMiddlewareWriteFailureDoesNotBreakRequest 断言写入失败不影响请求处理（Review Focus 5）。
func TestMiddlewareWriteFailureDoesNotBreakRequest(t *testing.T) {
	rec := New("x", nil)
	rec.writer = &failingWriter{err: errors.New("disk full")}
	rec.enabled.Store(true)

	warned := 0
	rec.onError = func(error) { warned++ }

	served := false
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		served = true
		w.WriteHeader(http.StatusOK)
	})
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Host = "h"
	rec.Middleware(next).ServeHTTP(httptest.NewRecorder(), req)

	if !served {
		t.Error("写入失败时下游 handler 仍必须被调用")
	}
	if warned != 1 {
		t.Errorf("写入失败应上报一次，实际 %d 次", warned)
	}
}

// TestMiddlewareRecordsLargeBody 断言超大 Body 完整记录、不截断（Review Focus 3）。
func TestMiddlewareRecordsLargeBody(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "requests.log")
	rec := New(path, nil)
	if err := rec.SetEnabled(true); err != nil {
		t.Fatal(err)
	}
	defer rec.Close()

	big := strings.Repeat("x", 8<<20)
	next := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		got, err := io.ReadAll(r.Body)
		if err != nil {
			t.Errorf("下游读取超大 Body 出错: %v", err)
		}
		if len(got) != len(big) {
			t.Errorf("下游读到的长度应为 %d，实际 %d", len(big), len(got))
		}
	})
	req := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", strings.NewReader(big))
	req.Host = "h"
	rec.Middleware(next).ServeHTTP(httptest.NewRecorder(), req)

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "----- BODY (8388608 bytes) -----") {
		t.Errorf("应完整记录 8MB Body，实际字节数标记缺失:\n%s", data[:min(200, len(data))])
	}
}
```

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test ./requestlog/...`
Expected: FAIL —— 编译错误 `undefined: Middleware`（或 `r.Middleware undefined`）。

- [ ] **Step 3: 实现 `requestlog/middleware.go`**

按上面「决定与算法」实现 `Middleware`、`readRequestBody`、`replayBody`、`reportError`。文件顶部注释写明：中间件**常驻**在 handler 外层；关闭态只做一次原子读并立即放行。

- [ ] **Step 4: 运行测试，确认通过**

Run: `go test ./requestlog/...`
Expected: PASS —— 全部用例通过。

- [ ] **Step 5: 提交**

```bash
git add requestlog/middleware.go requestlog/middleware_test.go
git commit -m "feat: capture and restore request bodies in request log middleware"
```

---

### Task 3: 托盘菜单与 `main` 编排

**Files:**
- Modify: `tray/tray.go`
- Create: `tray/tray_requestlog_test.go`
- Modify: `main.go`
- Create: `main_requestlog_test.go`

**Interfaces:**
- Consumes: Task 1 的 `requestlog.New` / `SetEnabled` / `Enabled` / `Close`，Task 2 的 `Recorder.Middleware`
- Produces:
  - `tray.Handlers` 新增字段 `OnToggleRequestLog func()`
  - `func (t *Tray) SyncMenuState(showLog, startup, requestLog bool)` —— **签名变化**：第三个参数是新增的
  - `func newRequestLogAction(h Handlers) *walk.Action`（不导出，供单测断言菜单项属性）
  - `main` 包内 `func toggleRequestLog(rec *requestlog.Recorder, pathErr error, warn func(error)) bool` —— 返回切换后的**实际**开启状态

**决定与算法（实现者不需要再猜的部分）：**

- `tray/tray.go`：
  - `Handlers` 增加 `OnToggleRequestLog func()`。
  - `Tray` 结构增加 `actRequestLog *walk.Action`。
  - 新增 `newRequestLogAction(h Handlers) *walk.Action`：`walk.NewAction()` → `SetText("记录请求到文件")` → `SetCheckable(true)` → 若 `h.OnToggleRequestLog != nil` 则 `act.Triggered().Attach(h.OnToggleRequestLog)`；返回该 action。**文案必须一字不差**。
  - `NewTray` 中用 `newRequestLogAction(h)` 创建并保存到 `t.actRequestLog`，加入菜单的位置固定为 **`actStartup` 之后、第一个分隔线之前**（与其它日志项同组）。
  - `SyncMenuState(showLog, startup, requestLog bool)`：设置三个勾选框。
- `main.go`：
  - 新增 import `"github.com/gjj2828/TinyProxyAPI/requestlog"`。
  - 启动时创建 recorder —— 位置固定在**创建托盘之前**（托盘回调会闭包捕获 `rec` 与 `reqLogPathErr`），且在 HTTP server 之前：
    ```go
    reqLogPath, reqLogPathErr := requestlog.DefaultPath()
    rec := requestlog.New(reqLogPath, func(err error) {
        logWin.AppendText("warn: request log failed: " + err.Error() + "\n")
    })
    ```
    注意：`requestlog.New` **不会打开文件**；`reqLogPathErr != nil` 时 `reqLogPath` 为空字符串，`SetEnabled(true)` 会返回明确错误。
  - 告警一律走 `logWin.AppendText`（与 `logSink` 同样的约束：`log` 包在 `out.Write` 期间持锁，在其内部调用 `log.*` 会死锁）。
  - HTTP server：`h := handler.NewProxyHandler(m, registry)` 之后，`srv := rec.Middleware(h)`，**`http.ListenAndServe(addr, srv)`**（`h` 本身仍交给 `applyReload` 更新 matcher，不要把 `srv` 传给 `applyReload`）。
  - 托盘回调：
    ```go
    OnToggleRequestLog: func() {
        enabled := toggleRequestLog(rec, reqLogPathErr, func(err error) {
            logWin.AppendText("warn: request log failed: " + err.Error() + "\n")
        })
        tr.SyncMenuState(logWin.IsVisible(), st.ShowLogOnStartup, enabled)
    },
    ```
  - `toggleRequestLog(rec, pathErr, warn)` 的语义：
    - `pathErr != nil` → `warn(pathErr)`，返回 `rec.Enabled()`（保持关闭）；
    - 否则 `if err := rec.SetEnabled(!rec.Enabled()); err != nil { warn(err) }`；
    - 最后返回 `rec.Enabled()` —— **打开失败时状态保持关闭**，菜单据此回到未勾选。
  - 所有已有的 `tr.SyncMenuState(...)` 调用点都要补上第三个参数 `rec.Enabled()`（共 5 处：`toggleLogWindow`、`activateLogWindow`、`NewTray` 之后建立初始状态、`logWin.SetOnHidden` 回调，以及新增的 `OnToggleRequestLog` 回调）。
  - 退出路径（`OnExit`）中，在 `os.Exit(0)` 之前调用 `_ = rec.Close()`（与 `sink.Close()` 并列），保证句柄释放、尾部内容落盘。

- [ ] **Step 1: 写失败的测试**

`tray/tray_requestlog_test.go`（package tray）：

```go
package tray

import (
	"testing"

	"github.com/lxn/walk"
)

// TestNewRequestLogActionMenuItem 断言菜单项文案与可勾选属性（Review Focus 5）。
func TestNewRequestLogActionMenuItem(t *testing.T) {
	act := newRequestLogAction(Handlers{OnToggleRequestLog: func() {}})
	if act.Text() != "记录请求到文件" {
		t.Errorf("菜单文案应为「记录请求到文件」，实际 %q", act.Text())
	}
	if !act.Checkable() {
		t.Error("菜单项应为可勾选")
	}
	if act.Checked() {
		t.Error("菜单项初始应为未勾选")
	}
}

// TestSyncMenuStateSetsRequestLogCheck 断言第三个勾选框同步（Review Focus 5）。
func TestSyncMenuStateSetsRequestLogCheck(t *testing.T) {
	tr := &Tray{
		actShowLog:    walk.NewAction(),
		actStartup:    walk.NewAction(),
		actRequestLog: walk.NewAction(),
	}
	tr.SyncMenuState(true, false, true)
	if !tr.actShowLog.Checked() {
		t.Error("「显示日志」勾选状态未同步")
	}
	if tr.actStartup.Checked() {
		t.Error("「日志启动时显示」勾选状态未同步")
	}
	if !tr.actRequestLog.Checked() {
		t.Error("「记录请求到文件」勾选状态未同步")
	}
	tr.SyncMenuState(false, true, false)
	if tr.actShowLog.Checked() || !tr.actStartup.Checked() || tr.actRequestLog.Checked() {
		t.Error("再次同步后勾选状态不正确")
	}
}
```

`main_requestlog_test.go`（package main）：

```go
package main

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/gjj2828/TinyProxyAPI/requestlog"
)

// TestToggleRequestLogEnablesAndDisables 断言开关往返（Review Focus 5）。
func TestToggleRequestLogEnablesAndDisables(t *testing.T) {
	dir := t.TempDir()
	rec := requestlog.New(filepath.Join(dir, "requests.log"), nil)

	if enabled := toggleRequestLog(rec, nil, func(error) {}); enabled {
		t.Error("首次切换应为开启")
	}
	if !rec.Enabled() {
		t.Error("recorder 应处于开启状态")
	}
	if enabled := toggleRequestLog(rec, nil, func(error) {}); enabled {
		t.Error("再次切换应为关闭")
	}
	if rec.Enabled() {
		t.Error("recorder 应处于关闭状态")
	}
}

// TestToggleRequestLogOpenFailureKeepsDisabled 断言打开失败时保持关闭并告警（Review Focus 5）。
func TestToggleRequestLogOpenFailureKeepsDisabled(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0644); err != nil {
		t.Fatal(err)
	}
	rec := requestlog.New(filepath.Join(blocker, "requests.log"), nil)

	warned := 0
	enabled := toggleRequestLog(rec, nil, func(error) { warned++ })
	if enabled {
		t.Error("打开失败后开关必须保持关闭")
	}
	if rec.Enabled() {
		t.Error("打开失败后 recorder 必须保持关闭")
	}
	if warned != 1 {
		t.Errorf("应告警一次，实际 %d 次", warned)
	}
}

// TestToggleRequestLogPathErrorWarns 断言路径不可用时的告警（Review Focus 5）。
func TestToggleRequestLogPathErrorWarns(t *testing.T) {
	rec := requestlog.New("", nil)
	warned := 0
	enabled := toggleRequestLog(rec, os.ErrNotExist, func(error) { warned++ })
	if enabled {
		t.Error("路径不可用时开关必须保持关闭")
	}
	if warned != 1 {
		t.Errorf("应告警一次，实际 %d 次", warned)
	}
}
```

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test ./tray/... ./...`
Expected: FAIL —— 编译错误 `undefined: newRequestLogAction`、`undefined: toggleRequestLog`、`SyncMenuState` 参数不匹配。

- [ ] **Step 3: 实现 `tray/tray.go` 的菜单改动**

按上面「决定与算法」修改：`Handlers` 加字段、`Tray` 加字段、新增 `newRequestLogAction`、`NewTray` 里创建并按固定位置加入菜单、`SyncMenuState` 增加第三个参数。

- [ ] **Step 4: 实现 `main.go` 的编排改动**

按上面「决定与算法」修改：创建 recorder、包装 handler、托盘回调、`toggleRequestLog` 辅助函数、补齐所有 `SyncMenuState` 调用点、退出时 `rec.Close()`。

- [ ] **Step 5: 运行测试，确认通过**

Run: `go test ./...`
Expected: PASS —— 全仓库测试通过（`main_test.go` 等既有测试若因 `SyncMenuState` 签名变化需要同步，**只允许改调用点补参数**，不得改动其它断言）。

- [ ] **Step 6: 静态检查**

Run: `gofmt -l .` 与 `go vet ./...`
Expected: 两者均无输出。

- [ ] **Step 7: 提交**

```bash
git add tray/tray.go tray/tray_requestlog_test.go main.go main_requestlog_test.go
git commit -m "feat: add tray toggle to record client requests to file"
```

---

### Task 4: 文档与整体验收

**Files:**
- Modify: `README.md`
- Modify: `README_EN.md`

**Interfaces:**
- Consumes: Task 1–3 的全部实现
- Produces: 面向用户的使用说明

- [ ] **Step 1: 写 `README.md` 的新章节**

在「日志窗口与日志文件」章节之后新增一节「请求调试记录（记录请求到文件）」，必须包含以下要点（措辞可润色，事实不得有出入）：

- 入口：托盘图标右键菜单 →「记录请求到文件」。
- **默认关闭**，且**不记住状态**：程序每次启动都是关闭的。
- 记录范围：TinyProxyAPI 收到的**所有** HTTP 请求，包含 `GET /v1/models`、未知路径、鉴权失败等。
- 记录内容：请求方法 / 路径 / HTTP 版本、全部请求头（含 `Authorization` 等敏感字段，**原样保留、不脱敏**）、**完整原始请求体**（不格式化、不截断）。
- 文件位置：`~/.tinyproxyapi/logs/requests.log`；**持续追加**，**不轮转**、不自动清理；重启后继续追加旧内容；需要清理时先关闭开关再手动删除该文件。
- ⚠️ 提醒：文件里会包含完整的 API Key 与请求内容，**属于敏感文件**，不要随手分享或提交到仓库。
- 关闭开关后立即停止记录并释放文件句柄。

同时在「特性」列表里补一条，例如：
`- **请求调试记录** - 托盘菜单可开启，把收到的客户端请求（请求头 + 原始请求体）追加写入独立文件，默认关闭且不记住状态`

- [ ] **Step 2: 写 `README_EN.md` 的对应章节**

内容与中文版**逐条对应**，同样包含：菜单入口、默认关闭且不持久化、记录范围、记录内容（敏感字段原样保留、Body 完整不截断）、文件路径、持续追加不轮转、敏感文件提醒、关闭后停止记录。特性列表也补一条对应英文条目。

- [ ] **Step 3: 全量验证**

Run: `gofmt -l .`、`go vet ./...`、`go test ./...`、`go build ./...`
Expected: 四条命令全部成功且 `gofmt -l .` 无输出。

- [ ] **Step 4: 提交**

```bash
git add README.md README_EN.md
git commit -m "docs: document request recording toggle"
```

- [ ] **Step 5: 手工验收（需在普通 PowerShell 中执行）**

DSH 工具通道里 `icacls` 无法提升完整性级别，构建出的 exe 在沙箱工作区中托盘图标必然失效，因此**托盘交互的验收必须由人在普通 PowerShell 里完成**。把下面的清单交给维护者执行：

1. 在 worktree 目录里用 `build.cmd` 构建（`icacls` 那一步必须在普通 PowerShell 中跑）。
2. 准备验收配置：把主工作区的 `config.toml` 拷到 worktree 根目录，**只改 `[server].addr` 为 `:3179`**（用显式 UTF-8 读写，别用 `Get-Content`/`Set-Content` 管道）。
3. 设置 `$env:TINYPROXYAPI_HOME = "$env:TEMP\tinyproxyapi\request-logging"` 后启动 `.\TinyProxyAPI.exe`。
4. 右键托盘 → 确认「记录请求到文件」默认**未勾选**。
5. 分别发出：一个正常 `POST /v1/chat/completions`、一个 `GET /v1/models`、一个未知路径请求。
6. 打开 `$env:TINYPROXYAPI_HOME\.tinyproxyapi\logs\requests.log`：确认三条记录都在，Header 完整，Body 与发出的字节一致，`----- BODY (N bytes) -----` 的 N 与实际长度相符。
7. 取消勾选：再发一个请求，确认文件**不再增长**。
8. 退出程序后重新启动：确认菜单回到**未勾选**，而 `requests.log` 仍保留此前内容（未被清空）。
