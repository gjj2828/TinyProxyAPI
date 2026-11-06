# 日志窗口滚动 / 截断 / 日志文件落盘 实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use subagent-driven-development (recommended) or executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 给托盘日志窗口加上垂直滚动条与「跟随底部 / 暂停跟随」能力，给窗口内容加可配置条数上限，并新增按体积轮转、跨重启保留的日志文件。

**Architecture:** 分三层落地。① `logfile` 包独立负责文件侧的 CRLF 规范化、启动标记、按体积轮转与默认路径解析，不依赖 GUI；② `tray` 包负责窗口侧，其中「账本与截断计算」是纯函数（不依赖 Win32），「视口读写」是一组薄薄的 Win32 原语，两者由 `LogWindow.AppendText` 按固定顺序编排；③ `main` 包用 `logSink` 把窗口与文件两个出口拼起来，并承接热重载。

**Tech Stack:** Go 1.26.5、Windows `lxn/win` + `lxn/walk`（标准 `EDIT` 控件）、`pelletier/go-toml/v2`。

**Spec:** `docs/superpowers/specs/2026-11-05-log-window-scrolling-and-log-file-design.md`（本计划逐条实现该设计；实施中若发现设计与实现冲突，先改设计再改代码）

## Global Constraints

- 平台：仅 Windows。所有 Win32 调用只能在 `//go:build windows` 的文件里出现；本项目本来就是纯 Windows 工程，不需要额外 build tag。
- 依赖：**不新增任何第三方依赖**。只允许使用 `github.com/lxn/win`、`github.com/lxn/walk`、标准库。
- 注释与文档：中文（沿用项目现状）。commit message：Conventional Commits 英文（`feat` / `fix` / `test` / `docs` / `chore`）。
- `config.toml` 的顶层 `allowed_keys` 必须留在**所有 `[table]` 之前**；新增的 `[log]` 段只能追加在文件末尾。
- 所有新配置项必须有默认值，且「缺省」与「显式写 0」语义不同的地方必须区分（用指针接收原始值）。
- 日志窗口的 EDIT 控件文本上限必须显式提到 `0xFFFFFFFF`（`EM_SETLIMITTEXT`），否则默认 30000 字符上限会静默丢弃新日志。
- `EM_LINESCROLL` 的**行数必须放 `lParam`**（`wParam` 是水平字符数），传错会静默不滚动。
- `logWriter.Write` / `logSink.Write` 内部**禁止调用任何 `log.*` 函数**（`log` 包在 `out.Write` 期间持有 `outMu`，同 goroutine 二次加锁会死锁）。失败上报只能直接写日志窗口控件。
- 单元测试不得依赖 walk 的消息循环：walk 的窗口只能在 `FormBase.Run()` 之后构造，测试进程里用**裸 Win32 `EDIT` 控件**（类名 `"EDIT"`、样式含 `WS_VSCROLL`）作为替身。
- 提交粒度：每个 Task 结束至少一次 `git commit`；commit 只包含本 Task 的文件。

## Review Focus

以下五类输入/状况规格书没有逐条钉死，但最容易在真实使用中咬人。每一类都已在下方对应 Task 中配了测试，**实现时不得删改这些断言的语义**。

1. **窗口隐藏或最小化时写入日志** → 视口必须落在底部，用户下次打开窗口直接看到最新日志，而不是停在上次的位置。（Task 5）
2. **用户正在窗口里选中文本时新日志到来** → 选区内容与位置都不能被新日志抢走；新日志只追加、不改选区。（Task 5）
3. **单条日志本身就超过 `max_lines`，或日志消息里带嵌入换行** → 窗口绝不能被清空、也不能错位；该条要保留到下一条日志到来时再裁。（Task 3 + Task 5）
4. **日志目录不可写 / 磁盘写失败** → 代理必须继续跑，且失败提示绝不能走 `log` 包（会死锁），只能落到窗口控件里。（Task 1 + Task 6）
5. **热重载把 `max_lines` 改小、或把 `log_to_file` 关掉** → 上限要立刻生效并裁剪；文件要立刻关闭且此后不再写入。（Task 6）

---

## File Structure

| 文件 | 责任 |
|---|---|
| `logfile/logfile.go`（新建） | CRLF 规范化、启动标记、默认路径解析、按体积轮转的 `Writer` |
| `logfile/logfile_test.go`（新建） | 轮转、份数上限、失败路径的单测 |
| `config/loader.go`（修改） | 新增 `[log]` 段的原始结构、默认值与校验 |
| `config/logconfig_test.go`（新建） | `[log]` 段解析 / 默认值 / 负数报错的单测 |
| `tray/logledger.go`（新建） | 纯账本：UTF-16 长度、硬行数、截断决策（不依赖 Win32） |
| `tray/logledger_test.go`（新建） | 账本与截断决策的单测 |
| `tray/editwin.go`（新建） | EDIT 控件的 Win32 原语（文本、选区、视口、贴底判定、滚动） |
| `tray/editwin_test.go`（新建） | 裸 EDIT 测试替身与原语单测（含「去掉 `WS_VSCROLL` 会失败」的对照） |
| `tray/logwindow.go`（修改） | 控件创建（`WS_VSCROLL` + `SetMaxLength`）、`AppendText` 重写、截断与视口编排、`SetMaxLines` |
| `tray/logwindow_scroll_test.go`（新建） | 跟随 / 暂停跟随 / 截断 / 选区保持的集成单测 |
| `tray/logwindow_newline_test.go`（修改） | 原 `appendSink` 测试改用新的 `editor` 缝 |
| `main.go`（修改） | `logSink`（窗口 + 文件双出口）、启动标记、失败降级、热重载推送、退出关闭 |
| `main_test.go`（修改） | `applyReload` 签名变化后的调用点 |
| `main_log_test.go`（新建） | `logSink` 的双写、失败不递归、热重载开关的单测 |
| `config.toml.example`（修改） | 末尾追加 `[log]` 段 |
| `README.md` / `README_EN.md`（修改） | 新增「日志窗口与日志文件」说明；项目结构补 `logfile` |

---

### Task 1: `logfile` 包 —— 轮转写入器与路径解析

**Files:**
- Create: `logfile/logfile.go`
- Test: `logfile/logfile_test.go`

**Interfaces:**
- Consumes: 无（纯标准库）
- Produces（后续 Task 依赖，签名必须一字不差）：
  - `func ToCRLF(s string) string` —— 把换行统一成 CRLF（**唯一的 CRLF 规范化实现**，见下方算法）
  - `func StartupMarker(now time.Time) string` —— 返回 `"===== TinyProxyAPI started 2006-01-02 15:04:05 =====\r\n"`
  - `func DefaultDir() (string, error)` —— 日志目录：`~/.tinyproxyapi/logs`
  - `func DefaultPath() (string, error)` —— 日志文件全路径：`<DefaultDir()>/tinyproxyapi.log`
  - `type Writer struct`（不导出字段）
  - `func New(path string, maxBytes int64, keep int) (*Writer, error)`
  - `func (w *Writer) Write(p []byte) (int, error)`
  - `func (w *Writer) Close() error`
  - `func (w *Writer) SetLimits(maxBytes int64, keep int)` —— 热重载改参数，**下次轮转生效**
  - `func (w *Writer) Path() string`

**决定与算法（实现者不需要再猜的部分）:**

- `ToCRLF`：三步固定顺序 —— 先 `strings.ReplaceAll(s, "\r\n", "\n")`，再 `strings.ReplaceAll(s, "\r", "\n")`，最后 `strings.ReplaceAll(s, "\n", "\r\n")`。直接对 LF 做替换会把 `"\r\n"` 变成 `"\r\r\n"`，多出来的 CR 会被控件吃掉导致行数少一行。
- `StartupMarker`：格式串 `"===== TinyProxyAPI started " + now.Format("2006-01-02 15:04:05") + " =====\r\n"`。
- `DefaultDir()` 的降级顺序（与 `state.DefaultPath` 同策略）：① `os.UserHomeDir()` 可用且非空 → `<home>/.tinyproxyapi/logs`；② 否则 `os.Executable()` 可用 → `<exeDir>/logs`；③ 否则 `os.TempDir()` 下的 `.tinyproxyapi/logs`。任何一步都返回**绝对路径**；全部失败时返回错误。
- `New(path, maxBytes, keep)`：
  - `keep < 1` 视为 `1`（连当前文件都保不住意味着写完即丢，等价于关闭日志文件，不允许）。
  - `maxBytes <= 0` 表示**不按体积轮转**（文件无限增长，仅供排障用）。
  - 先 `os.MkdirAll(filepath.Dir(path), 0755)`，再以 `O_CREATE|O_APPEND|O_WRONLY`（0644）打开文件。**目录不存在要能自动创建**；打不开则返回错误，由调用方降级。
  - 打开时用 `f.Stat()` 取当前文件大小作为 `size`（跨重启续写时不能把已有内容算丢）。
- 轮转判定（`Write` 内）：`maxBytes > 0 && w.size + int64(len(p)) > w.maxBytes` → 先轮转再写。**比较用「当前大小 + 本次写入长度」**，不是只看当前大小。
- 轮转动作（`rotate()`）：关闭当前文件 → 若 `keep <= 1`，直接删除当前文件；否则把备份整体后移（`path.1`→`path.2`→…，先删掉最老的 `path.(keep-1)`，再逐个 `Rename`）→ 把当前文件 `Rename` 成 `path.1` → 重新以 `O_CREATE|O_APPEND|O_WRONLY` 打开 `path`（**用 APPEND 而不是 TRUNC**：万一 rename 失败，当前文件内容不能丢）→ `size = 0`。
- 备份命名：`path + ".1"`、`path + ".2"`…… 当前文件就是 `path` 本身。`keep` 是**含当前文件的总份数**：`keep = 3` → 当前 + `.1` + `.2`，磁盘占用上界 `keep × maxBytes`。
- `SetLimits`：只更新 `maxBytes` 与 `keep`，**不立即删备份、不立即轮转**（规格书明确「下次轮转时生效」）。`keep < 1` 同样归一到 `1`。
- `Write` 失败要返回错误，**绝不 panic、绝不吞掉**；`Close` 幂等（重复调用返回 nil）。

- [ ] **Step 1: 写失败的测试**

在 `logfile/logfile_test.go` 写以下测试（先只写测试，暂不写实现）：

```go
package logfile

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestToCRLF(t *testing.T) {
	cases := []struct{ in, want string }{
		{"a\nb\n", "a\r\nb\r\n"},
		{"a\r\nb\r\n", "a\r\nb\r\n"},
		{"a\nb\r\nc\r", "a\r\nb\r\nc\r\n"},
		{"abc", "abc"},
		{"", ""},
	}
	for _, c := range cases {
		if got := ToCRLF(c.in); got != c.want {
			t.Errorf("ToCRLF(%q) = %q, want %q", c.in, got, c.want)
		}
	}
}

func TestStartupMarkerFormat(t *testing.T) {
	got := StartupMarker(time.Date(2026, 11, 5, 12, 0, 0, 0, time.Local))
	want := "===== TinyProxyAPI started 2026-11-05 12:00:00 =====\r\n"
	if got != want {
		t.Errorf("StartupMarker = %q, want %q", got, want)
	}
}

func TestWriterRotatesBySize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tinyproxyapi.log")
	w, err := New(path, 100, 3)
	if err != nil { t.Fatal(err) }
	defer w.Close()

	if _, err := w.Write([]byte(strings.Repeat("a", 60))); err != nil { t.Fatal(err) }
	if _, err := w.Write([]byte(strings.Repeat("b", 60))); err != nil { t.Fatal(err) }

	bak, err := os.ReadFile(path + ".1")
	if err != nil { t.Fatalf("backup .1 missing: %v", err) }
	if len(bak) != 60 || !strings.HasPrefix(string(bak), "a") {
		t.Errorf("backup .1 = %q, want 60 bytes of 'a'", bak)
	}
	cur, err := os.ReadFile(path)
	if err != nil { t.Fatal(err) }
	if len(cur) != 60 || !strings.HasPrefix(string(cur), "b") {
		t.Errorf("current = %q, want 60 bytes of 'b'", cur)
	}
}

func TestWriterKeepsAtMostKeepFiles(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tinyproxyapi.log")
	w, err := New(path, 50, 3)
	if err != nil { t.Fatal(err) }
	defer w.Close()

	for i := 0; i < 20; i++ {
		if _, err := w.Write([]byte(strings.Repeat("x", 40))); err != nil { t.Fatal(err) }
	}
	if _, err := os.Stat(path + ".3"); !os.IsNotExist(err) {
		t.Errorf("keep=3 时不应存在 %s.3", path)
	}
	if _, err := os.Stat(path + ".2"); err != nil {
		t.Errorf("keep=3 时应存在 %s.2: %v", path, err)
	}
}

func TestWriterSetLimitsAppliesAtNextRotation(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "tinyproxyapi.log")
	w, err := New(path, 1<<20, 3)
	if err != nil { t.Fatal(err) }
	defer w.Close()

	if _, err := w.Write([]byte(strings.Repeat("a", 10))); err != nil { t.Fatal(err) }
	w.SetLimits(20, 3)
	if _, err := w.Write([]byte(strings.Repeat("b", 20))); err != nil { t.Fatal(err) }

	if _, err := os.Stat(path + ".1"); err != nil {
		t.Errorf("SetLimits 后应在下次轮转生效，缺 %s.1: %v", path, err)
	}
}

func TestNewFailsWhenDirNotCreatable(t *testing.T) {
	dir := t.TempDir()
	blocker := filepath.Join(dir, "blocker")
	if err := os.WriteFile(blocker, []byte("x"), 0644); err != nil { t.Fatal(err) }
	// blocker 是普通文件，不能当目录用
	if _, err := New(filepath.Join(blocker, "sub", "tinyproxyapi.log"), 1024, 3); err == nil {
		t.Error("目录不可创建时 New 应返回错误")
	}
}

func TestDefaultPathIsAbsolute(t *testing.T) {
	p, err := DefaultPath()
	if err != nil { t.Fatal(err) }
	if !filepath.IsAbs(p) { t.Errorf("DefaultPath 必须返回绝对路径，得到 %q", p) }
	if filepath.Base(p) != "tinyproxyapi.log" {
		t.Errorf("DefaultPath 文件名应为 tinyproxyapi.log，得到 %q", filepath.Base(p))
	}
}
```

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test ./logfile/...`
Expected: FAIL —— 编译错误 `undefined: ToCRLF`（以及 `undefined: New` 等）。

- [ ] **Step 3: 实现 `logfile/logfile.go`**

按上面「决定与算法」实现全部导出符号。文件顶部写明三件事：① 本包不认识 GUI，只管文件；② CRLF 规范化在这里是唯一实现，`tray` 与 `main` 都用它；③ 轮转按体积而非按启动次数。

- [ ] **Step 4: 运行测试，确认通过**

Run: `go test ./logfile/... -v`
Expected: PASS（全部用例 ok）。

- [ ] **Step 5: 提交**

```bash
git add logfile/
git commit -m "feat: add logfile package with size-based rotation"
```

---

### Task 2: `config` 包 —— `[log]` 段

**Files:**
- Modify: `config/loader.go`
- Test: `config/logconfig_test.go`（新建）

**Interfaces:**
- Consumes: 无
- Produces:
  - `type LogConfig struct { MaxLines int; LogToFile bool; MaxFileMB int; KeepFiles int }`
  - `Config.Log LogConfig`（`Config` 结构体新增字段）
  - 默认值常量：`DefaultMaxLines = 1000`、`DefaultMaxFileMB = 1`、`DefaultKeepFiles = 3`、`DefaultLogToFile = true`

**决定与算法:**

- 原始结构用**指针字段**接收，才能区分「没写」与「显式写 0」：

```go
type rawLogConfig struct {
	MaxLines  *int  `toml:"max_lines"`
	LogToFile *bool `toml:"log_to_file"`
	MaxFileMB *int  `toml:"max_file_mb"`
	KeepFiles *int  `toml:"keep_files"`
}
```

`rawConfig` 里加 `Log *rawLogConfig`（整个 `[log]` 段缺省时为 nil）。

- 取值规则（**逐条照抄**）：
  - `MaxLines`：段缺省 → `1000`；显式写了 → 用写的值，**显式写 `0` 表示不限制**。
  - `LogToFile`：段缺省 → `true`；显式写了 → 用写的值（`false` 生效）。
  - `MaxFileMB`：段缺省 → `1`；显式写了 → 用写的值（`0` 表示不按体积轮转）。
  - `KeepFiles`：段缺省 → `3`；显式写了 → 用写的值（`< 1` 归一到 `1`，由 `logfile.New` 兜底）。
- 校验（与现有 `rpm` 负数报错的风格一致）：`MaxLines < 0`、`MaxFileMB < 0`、`KeepFiles < 0` 任一成立 → 返回错误，错误信息形如
  `config: [log].max_lines must not be negative, got -1`。
- `[log]` 段整体缺省**不算错误**，走默认值。

- [ ] **Step 1: 写失败的测试**

新建 `config/logconfig_test.go`：

```go
package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func writeConfig(t *testing.T, body string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), "config.toml")
	if err := os.WriteFile(p, []byte(body), 0644); err != nil { t.Fatal(err) }
	return p
}

func TestLogSectionDefaults(t *testing.T) {
	p := writeConfig(t, "allowed_keys = [\"k\"]\n")
	cfg, err := LoadConfig(p)
	if err != nil { t.Fatal(err) }
	if cfg.Log.MaxLines != 1000 { t.Errorf("MaxLines 默认应为 1000，实际 %d", cfg.Log.MaxLines) }
	if !cfg.Log.LogToFile { t.Error("LogToFile 默认应为 true") }
	if cfg.Log.MaxFileMB != 1 { t.Errorf("MaxFileMB 默认应为 1，实际 %d", cfg.Log.MaxFileMB) }
	if cfg.Log.KeepFiles != 3 { t.Errorf("KeepFiles 默认应为 3，实际 %d", cfg.Log.KeepFiles) }
}

func TestLogSectionParsed(t *testing.T) {
	p := writeConfig(t, "allowed_keys = [\"k\"]\n\n[log]\nmax_lines = 500\nlog_to_file = false\nmax_file_mb = 8\nkeep_files = 5\n")
	cfg, err := LoadConfig(p)
	if err != nil { t.Fatal(err) }
	if cfg.Log.MaxLines != 500 || cfg.Log.LogToFile || cfg.Log.MaxFileMB != 8 || cfg.Log.KeepFiles != 5 {
		t.Errorf("[log] 解析错误: %+v", cfg.Log)
	}
}

func TestLogMaxLinesZeroMeansUnlimited(t *testing.T) {
	p := writeConfig(t, "allowed_keys = [\"k\"]\n\n[log]\nmax_lines = 0\n")
	cfg, err := LoadConfig(p)
	if err != nil { t.Fatal(err) }
	if cfg.Log.MaxLines != 0 { t.Errorf("显式 max_lines=0 应保留 0，实际 %d", cfg.Log.MaxLines) }
}

func TestLogNegativeValuesRejected(t *testing.T) {
	for _, body := range []string{
		"[log]\nmax_lines = -1\n",
		"[log]\nmax_file_mb = -1\n",
		"[log]\nkeep_files = -1\n",
	} {
		p := writeConfig(t, "allowed_keys = [\"k\"]\n\n"+body)
		_, err := LoadConfig(p)
		if err == nil { t.Fatalf("%q 应报配置错误", body) }
		if !strings.Contains(err.Error(), "[log]") {
			t.Errorf("错误信息应指明 [log] 段，实际: %v", err)
		}
	}
}
```

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test ./config/...`
Expected: FAIL —— 编译错误 `cfg.Log undefined` / `undefined: LogConfig`。

- [ ] **Step 3: 实现**

在 `config/loader.go` 中新增 `LogConfig`、`rawLogConfig`，给 `Config` 加 `Log LogConfig` 字段、给 `rawConfig` 加 `Log *rawLogConfig`，在 `LoadConfig` 中按上面的取值规则填默认值并做负数校验。

- [ ] **Step 4: 运行测试，确认通过**

Run: `go test ./config/... -v`
Expected: PASS（既有 loader 测试也必须仍然 PASS）。

- [ ] **Step 5: 提交**

```bash
git add config/
git commit -m "feat: add [log] config section"
```

---

### Task 3: `tray` 包 —— 纯账本与截断决策（不依赖 Win32）

**Files:**
- Create: `tray/logledger.go`
- Test: `tray/logledger_test.go`（新建）

**Interfaces:**
- Consumes: 无
- Produces（Task 5 会调用，签名必须一字不差）：
  - `func utf16Len(s string) int` —— 字符串的 UTF-16 码元长度（`utf16.Encode` 后取长度；emoji 等增补平面字符算 2）
  - `func hardLines(s string) int` —— 硬行数：按 `\n` 切分的段数；无 `\n` 时为 1
  - `type record struct { utf16Len int; hardLines int }`
  - `type ledger struct { records []record; lines int }`
  - `func (l *ledger) append(text string)` —— 记一条（`text` 已是 CRLF 规范化后的文本）
  - `func (l *ledger) trim(maxLines int) (cut int, dropped int, ok bool)` —— 截断决策，`cut` 是被丢弃前缀的 UTF-16 码元长度
  - `func (l *ledger) count() int` —— 记录条数
  - `func (l *ledger) totalUTF16() int` —— 全部记录的 UTF-16 码元长度之和

**决定与算法:**

- `hardLines`：`strings.Count(s, "\n")`，若为 0 则返回 1（一条无换行的记录仍占一行）。
- `trim(maxLines)` 的语义（**逐条照抄，实现时不要自由发挥**）：
  1. `maxLines <= 0` → 不截断，返回 `(0, 0, false)`（`0` = 不限制）。
  2. `l.lines <= maxLines` → 不截断，返回 `(0, 0, false)`。
  3. 否则寻找**最小**的 `k`（`1 <= k <= len(l.records)-1`），使得剩余记录 `l.records[k:]` 的硬行数之和 `<= maxLines/2`（整数除法）。
  4. 若不存在这样的 `k`（例如最后一条记录本身就超过 `maxLines/2`），取 `k = len(l.records)-1`；若 `len(l.records) == 1` 则 `k = 0`（**永不丢弃最后一条记录**），此时返回 `(0, 0, false)`。
  5. `cut` = 被丢弃的 `l.records[:k]` 的 `utf16Len` 之和；`dropped` = `k`。
  6. 截断后账本自身被更新：移除前 `k` 条记录，`l.lines` 减去被丢弃记录的硬行数。
  7. 返回 `(cut, dropped, true)`。
- **计量单位**：`maxLines` 与「累计行数」都是**硬行数**（`hardLines`），不是字符长度、不是 UTF-16 码元数。UTF-16 长度只用来算被删前缀有多长（`cut`）。因此「单条记录超过 max_lines」指的是**它的硬行数超过 max_lines**（消息里带嵌入换行），而不是它的字符数多。
- 「丢弃最旧的一半」而不是「刚好不超限」：裁剪频率降到 `maxLines/2` 分之一，窗口大小在 `maxLines/2` 与 `maxLines` 之间波动，对用户不可感知。

- [ ] **Step 1: 写失败的测试**

新建 `tray/logledger_test.go`：

```go
package tray

import (
	"strings"
	"testing"
)

func TestUtf16LenCountsCodeUnits(t *testing.T) {
	if got := utf16Len("abc"); got != 3 { t.Errorf("utf16Len(abc)=%d, want 3", got) }
	if got := utf16Len("😀"); got != 2 { t.Errorf("utf16Len(😀)=%d, want 2（增补平面字符占 2 个码元）", got) }
	if got := utf16Len("a\r\n"); got != 3 { t.Errorf("utf16Len(a\\r\\n)=%d, want 3", got) }
}

func TestHardLines(t *testing.T) {
	cases := []struct{ in string; want int }{
		{"a\r\n", 1}, {"a\r\nb\r\n", 2}, {"abc", 1}, {"a\r\nb\r\nc\r\n", 3},
	}
	for _, c := range cases {
		if got := hardLines(c.in); got != c.want {
			t.Errorf("hardLines(%q)=%d, want %d", c.in, got, c.want)
		}
	}
}

func TestLedgerAppendAccounting(t *testing.T) {
	var l ledger
	l.append("line one\r\n")
	l.append("line two\r\n")
	if l.count() != 2 { t.Errorf("count=%d, want 2", l.count()) }
	if l.lines != 2 { t.Errorf("lines=%d, want 2", l.lines) }
	if l.totalUTF16() != utf16Len("line one\r\nline two\r\n") {
		t.Errorf("totalUTF16=%d 不等于实际写入长度", l.totalUTF16())
	}
}

func TestLedgerTrimDropsOldestHalf(t *testing.T) {
	var l ledger
	for i := 0; i < 30; i++ {
		l.append(strings.Repeat("x", 10) + "\r\n")
	}
	cut, dropped, ok := l.trim(20)
	if !ok { t.Fatal("lines(30) > maxLines(20) 时应触发截断") }
	if dropped != 20 { t.Errorf("dropped=%d, want 20（保留到 maxLines/2=10 行）", dropped) }
	if cut != 20*12 { t.Errorf("cut=%d, want %d", cut, 20*12) }
	if l.lines != 10 { t.Errorf("截断后 lines=%d, want 10", l.lines) }
	if l.count() != 10 { t.Errorf("截断后 count=%d, want 10", l.count()) }
}

func TestLedgerTrimNoopWhenUnderLimit(t *testing.T) {
	var l ledger
	l.append("a\r\n")
	if _, _, ok := l.trim(10); ok { t.Error("未超限时不应截断") }
	if _, _, ok := l.trim(0); ok { t.Error("maxLines=0（不限制）时不应截断") }
}

func TestLedgerTrimNeverDropsLastRecord(t *testing.T) {
	var l ledger
	l.append(strings.Repeat("y", 40) + "\r\n") // 单条记录的硬行数只有 1
	if _, _, ok := l.trim(3); ok { t.Error("未超限时不应截断") }
	if l.count() != 1 { t.Errorf("count=%d, want 1", l.count()) }
}

func TestLedgerTrimNextRecordDropsOversizedOne(t *testing.T) {
	var l ledger
	// 这条记录的硬行数（5 行）本身就超过 maxLines=3，
	// 规格书规定：此时保留该条（窗口行数短暂超限），下一条日志到来时再裁。
	l.append("l1\r\nl2\r\nl3\r\nl4\r\nl5\r\n")
	l.append("small\r\n")
	_, dropped, ok := l.trim(3)
	if !ok { t.Fatal("下一条日志到来时应触发截断") }
	if dropped != 1 { t.Errorf("dropped=%d, want 1", dropped) }
	if l.count() != 1 { t.Errorf("count=%d, want 1", l.count()) }
	if l.lines != 1 { t.Errorf("lines=%d, want 1", l.lines) }
}
```

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test ./tray/... -run TestUtf16Len -v`
Expected: FAIL —— 编译错误 `undefined: utf16Len`。

- [ ] **Step 3: 实现 `tray/logledger.go`**

按上面的算法实现。注意 `utf16Len` 用 `len(utf16.Encode([]rune(s)))`；`ledger` 的字段不要导出（测试与实现同包，可直接访问）。

- [ ] **Step 4: 运行测试，确认通过**

Run: `go test ./tray/... -v`
Expected: PASS（`tray` 包既有测试也必须仍然 PASS）。

- [ ] **Step 5: 提交**

```bash
git add tray/logledger.go tray/logledger_test.go
git commit -m "feat: add GUI-independent log ledger with truncation policy"
```

---

### Task 4: `tray` 包 —— EDIT 控件的 Win32 原语与测试替身

**Files:**
- Create: `tray/editwin.go`
- Test: `tray/editwin_test.go`（新建）

**Interfaces:**
- Consumes: 无
- Produces（Task 5 依赖）：
  - `type editor interface { Handle() win.HWND; SendMessage(msg uint32, wParam, lParam uintptr) uintptr }`
    —— `*walk.TextEdit` 天然满足（`walk.WindowBase` 同时有 `Handle()` 与 `SendMessage()`）
  - `type rawEdit win.HWND` —— 测试替身：`Handle()` 返回自身，`SendMessage()` 转发给 `win.SendMessage`
  - `func editTextLength(e editor) int` —— `WM_GETTEXTLENGTH`（UTF-16 码元数；**lxn/win 没有 `EM_GETTEXTLENGTH` 常量，用 `WM_GETTEXTLENGTH`**）
  - `func editGetText(e editor) string` —— `WM_GETTEXT`（测试用）
  - `func editReplaceSel(e editor, s string)` —— `EM_REPLACESEL`
  - `func editSetSelection(e editor, start, end int)` —— `EM_SETSEL`
  - `func editGetSelection(e editor) (int, int)` —— `EM_SETSEL(-1,-1)` + `EM_GETSEL`
  - `func editFirstVisibleLine(e editor) int` —— `EM_GETFIRSTVISIBLELINE`
  - `func editLineCount(e editor) int` —— `EM_GETLINECOUNT`（**显示行**数，含软换行）
  - `func editIsAtBottom(e editor) bool` —— `GetScrollInfo(SB_VERT)`；判定式 `NPos >= NMax-NPage+1`
  - `func editScrollLines(e editor, delta int)` —— `EM_LINESCROLL`，**行数放 `lParam`**
  - `func editScrollToBottom(e editor)` —— `editScrollLines(e, 1<<20)`
  - `func editScrollToLine(e editor, target int)` —— 相对滚动到目标显示行
  - `func editGetLineText(e editor, line int) string` —— `EM_GETLINE`（测试用，取某显示行文本）

**决定与算法:**

- `editIsAtBottom`：`GetScrollInfo` **失败**（没有 `WS_VSCROLL`）时返回 `true`——把「无法判定」当作「在底部」，行为退化为「总是跟随」，这正是加滚动条之前的安全默认。
- `editScrollLines(e, delta)`：`SendMessage(EM_LINESCROLL, 0, uintptr(int32(delta)))`。**`wParam` 传 0、`lParam` 传行数**；把行数误传到 `wParam` 会完全不滚动且没有任何报错。
- `editScrollToBottom`：`delta = 1<<20`，越界会被控件自动钳位到底部。
- `editScrollToLine(e, target)`：`delta = target - editFirstVisibleLine(e)`，再 `editScrollLines(e, delta)`（相对滚动，负数向上）。
- `editGetSelection`：**只读操作**——直接发 `EM_GETSEL` 取 `start`/`end` 两个 `DWORD`，**绝不能用 `EM_SETSEL` 去"准备"选区**。实测：`EM_SETSEL(-1,-1)` 不是「选中全部」，而是把选区折叠到光标；`EM_SETSEL(0,-1)` 虽能选中全部，但**会清掉用户的选区**——Task 5 的「追加后用户选区不变」直接依赖这里是无副作用的读。没有选中文本时 `EM_GETSEL` 返回 `start == end`（即光标位置）。
- `editGetText`：先 `WM_GETTEXTLENGTH` 取长度，再分配 `[]uint16` 缓冲，用 `WM_GETTEXT` 取回。
- `editGetLineText`：注意 `EM_GETLINE` 在**多行** EDIT 上一律返回 0（只对单行有效），因此改用 `EM_LINEINDEX` 取该显示行的起始字符偏移，再用 `WM_GETTEXT` 取全文并切出该行（按 `\r\n` 切分）。
- 测试夹具必须 `runtime.LockOSThread()`：Go 的 goroutine 迁移会让 `SendMessage` 把消息跨线程投递给一个从不泵消息的 Go M，导致随机挂死（实测挂死率约 1/3，与文本量无关）。加锁后不再复现。生产代码不受此影响（walk 走自己的消息循环）。
- 测试替身 `rawEdit` 只用于 `tray` 包内的测试；生产代码不需要它。

- [ ] **Step 1: 写失败的测试（含裸 EDIT 测试夹具）**

新建 `tray/editwin_test.go`。测试夹具要点：

  - 父窗口放在屏幕外（`-3000, -3000`），避免测试期间在桌面上闪现。
  - 父窗口类名 `"TinyProxyAPIEditProbe"`，用 `sync.Once` 只注册一次（重复 `RegisterClassEx` 会失败）。
  - 子控件是标准 `EDIT` 控件，样式：`WS_CHILD|WS_VISIBLE|WS_TABSTOP|ES_MULTILINE|ES_WANTRETURN|ES_READONLY` **加上 `WS_VSCROLL`**（`ES_READONLY` 不影响滚动）。
  - 尺寸 900×700（足够放下 200 行）。
  - 创建后立刻 `SendMessage(EM_SETLIMITTEXT, 0xFFFFFFFF, 0)`。
  - 夹具签名：`func newTestEdit(t *testing.T, withVScroll bool) editor`，`t.Cleanup` 里销毁控件与父窗口。

```go
package tray

import (
	"sync"
	"syscall"
	"testing"
	"unsafe"

	"github.com/lxn/win"
)

var editProbeClassOnce sync.Once
var editProbeClassName *uint16
var editProbeHInstance win.HINSTANCE

func ensureEditProbeClass(t *testing.T) {
	t.Helper()
	editProbeClassOnce.Do(func() {
		editProbeClassName = utf16Ptr(t, "TinyProxyAPIEditProbe")
		var wc win.WNDCLASSEX
		wc.CbSize = uint32(unsafe.Sizeof(wc))
		wc.LpfnWndProc = syscall.NewCallback(probeWndProc)
		wc.HInstance = win.GetModuleHandle(nil)
		wc.LpszClassName = editProbeClassName
		if win.RegisterClassEx(&wc) == 0 {
			t.Fatal("RegisterClassEx failed")
		}
	})
}

func newTestEdit(t *testing.T, withVScroll bool) editor {
	t.Helper()
	ensureEditProbeClass(t)

	parent := win.CreateWindowEx(
		0, editProbeClassName, utf16Ptr(t, "parent"),
		win.WS_OVERLAPPEDWINDOW,
		-3000, -3000, 1000, 800, 0, 0, win.GetModuleHandle(nil), nil)
	if parent == 0 {
		t.Fatal("CreateWindowEx parent failed")
	}
	t.Cleanup(func() { win.DestroyWindow(parent) })

	style := uint32(win.WS_CHILD | win.WS_VISIBLE | win.WS_TABSTOP |
		win.ES_MULTILINE | win.ES_WANTRETURN | win.ES_READONLY)
	if withVScroll {
		style |= win.WS_VSCROLL
	}
	h := win.CreateWindowEx(win.WS_EX_CLIENTEDGE, utf16Ptr(t, "EDIT"), nil,
		style, 0, 0, 900, 700, parent, 0, win.GetModuleHandle(nil), nil)
	if h == 0 {
		t.Fatal("CreateWindowEx EDIT failed")
	}
	t.Cleanup(func() { win.DestroyWindow(h) })

	// 解除默认的 30000 字符上限，否则写超过 30000 码元时新内容被静默丢弃
	win.SendMessage(h, win.EM_SETLIMITTEXT, 0xFFFFFFFF, 0)
	return rawEdit(h)
}

func TestEditScrollInfoRequiresVScroll(t *testing.T) {
	withBar := newTestEdit(t, true)
	noBar := newTestEdit(t, false)

	var si win.SCROLLINFO
	si.CbSize = uint32(unsafe.Sizeof(si))
	si.FMask = win.SIF_ALL
	if !win.GetScrollInfo(withBar.Handle(), win.SB_VERT, &si) {
		t.Fatal("带 WS_VSCROLL 的控件 GetScrollInfo 应成功")
	}
	if win.GetScrollInfo(noBar.Handle(), win.SB_VERT, &si) {
		t.Error("没有 WS_VSCROLL 的控件 GetScrollInfo 应失败——这正是本次要修的根因")
	}
}

func TestEditScrollLinesMovesViewport(t *testing.T) {
	e := newTestEdit(t, true)
	for i := 0; i < 200; i++ {
		editReplaceSel(e, "line\r\n")
	}
	editScrollToBottom(e)
	before := editFirstVisibleLine(e)

	editScrollLines(e, -3)
	if after := editFirstVisibleLine(e); after >= before {
		t.Errorf("向上滚动 3 行后 first 应变小：before=%d after=%d", before, after)
	}
}

func TestEditScrollToBottom(t *testing.T) {
	e := newTestEdit(t, true)
	for i := 0; i < 200; i++ {
		editReplaceSel(e, "line\r\n")
	}
	editScrollLines(e, -50)
	editScrollToBottom(e)
	if !editIsAtBottom(e) {
		t.Error("滚到底后应处于贴底状态")
	}
}

func TestEditSetLimitTextAllowsMoreThanDefaultLimit(t *testing.T) {
	e := newTestEdit(t, true)
	for i := 0; i < 1000; i++ {
		editReplaceSel(e, fmt.Sprintf("line %04d a log line that is long enough to matter\r\n", i))
	}
	if got := editTextLength(e); got <= 30000 {
		t.Errorf("文本长度 %d 应超过默认的 30000 上限", got)
	}
	// 关键断言：默认 30000 上限下，写超限的新内容会被静默丢弃，控件里留下的是旧内容。
	if !strings.Contains(editGetText(e), "line 0999") {
		t.Error("最新的第 1000 条应仍在控件里（默认 30000 字符上限会把它静默丢弃）")
	}
}
```

（该测试文件需要 `fmt` 与 `strings` 两个 import。）

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test ./tray/... -run TestEdit -v`
Expected: FAIL —— 编译错误 `undefined: rawEdit` / `undefined: editReplaceSel` 等。

- [ ] **Step 3: 实现 `tray/editwin.go`**

按上面的算法实现全部原语。注意 `win.SCROLLINFO` 的字段名是 `NMin/NMax/NPage/NPos`（`NPage` 是 `uint32`），`FMask` 用 `win.SIF_ALL`。

- [ ] **Step 4: 运行测试，确认通过**

Run: `go test ./tray/... -v`
Expected: PASS。特别确认 `TestEditScrollInfoRequiresVScroll` 通过——它同时证明了「去掉 `WS_VSCROLL` 就拿不到滚动信息」这条根因。

- [ ] **Step 5: 提交**

```bash
git add tray/editwin.go tray/editwin_test.go
git commit -m "feat: add Win32 edit control primitives for viewport management"
```

---

### Task 5: `tray` 包 —— 日志窗口集成（滚动条、跟随、截断）

**Files:**
- Modify: `tray/logwindow.go`
- Modify: `tray/logwindow_newline_test.go`（把 `appendSink` 缝换成 `editor` 缝）
- Create: `tray/logwindow_scroll_test.go`

**Interfaces:**
- Consumes: Task 3 的 `ledger` / `trim` / `append`；Task 4 的 `editor` 与全部原语。
- Produces（Task 6 依赖）：
  - `func (lw *LogWindow) AppendText(text string)` —— 行为重写（签名不变）
  - `func (lw *LogWindow) SetMaxLines(n int)` —— 设置上限并立即按新上限裁剪
  - `LogWindow` 结构体新增字段 `edit editor`、`maxLines int`、`led ledger`、`visibleFn func() bool`（可见性测试缝，nil 时走真实判定）

**决定与算法:**

**控件创建（`ShowLogWindow`）：**
- 改用 `walk.NewTextEditWithStyle(ml, win.WS_VSCROLL)`。walk 的 `NewTextEditWithStyle` 是**追加**样式（`WS_TABSTOP|WS_VISIBLE|ES_MULTILINE|ES_WANTRETURN|style`），不会丢掉 `ES_MULTILINE`。
- 创建后立刻 `te.SetMaxLength(4294967295)`（内部即 `EM_SETLIMITTEXT`），解除默认 30000 字符上限。**不加这一步，控件会在约 577 条日志后静默丢弃新内容。**
- `lw.edit = te`、`lw.maxLines` 由 `main` 通过 `SetMaxLines` 设置（默认 `0` = 不限制，`main` 会在启动时立刻按配置设置）。

**`AppendText` 的固定执行顺序（不得调换）：**

1. `text = toCRLF(text)`。
2. 取 `hwnd := lw.edit.Handle()`；记录变更前状态：
   - `wasAtBottom := editIsAtBottom(lw.edit)`
   - `oldFirst := editFirstVisibleLine(lw.edit)`
   - `selS, selE := editGetSelection(lw.edit)`
3. 写入：`editSetSelection(lw.edit, editTextLength(lw.edit), editTextLength(lw.edit))` → `editReplaceSel(lw.edit, text)` → `editSetSelection(lw.edit, selS, selE)`（恢复用户原有选区）。
   - 选区恢复放在写入之后、截断之前；截断会再次调整选区（见第 4 步）。
4. 账本：`lw.led.append(text)`。
5. 截断（仅当 `lw.maxLines > 0`）：`cut, dropped, ok := lw.led.trim(lw.maxLines)`；`ok` 为真时：
   - `beforeLines := editLineCount(lw.edit)`；
   - `editSetSelection(lw.edit, 0, cut)` + `editReplaceSel(lw.edit, "")`（**按前缀一次性删除**，只需 2 条消息，与被删行数无关）；
   - `afterLines := editLineCount(lw.edit)`；`removedDisplayLines := beforeLines - afterLines`（用控件自己的显示行计数差，**不要自己推算软换行**）；
   - 选区处理：若 `selE <= cut`（选区整体落在被删区间内）→ 选区失效（置为 `0, 0`）；否则 → 选区整体前移 `cut`（`selS-cut, selE-cut`）；
   - 视口恢复目标记为 `target = oldFirst - removedDisplayLines`（下限 0）。
6. 视口归位：
   - 窗口不可见（隐藏或最小化）→ `editScrollToBottom`；
   - 否则若 `wasAtBottom` → `editScrollToBottom`（跟随）；
   - 否则 → `editScrollToLine(lw.edit, target)`（暂停跟随：视口停在用户正在看的位置；`target` 在未截断时等于 `oldFirst`）。
7. 「窗口不可见」的判定：`lw.visibleFn` 非 nil 时直接用它（测试缝）；否则 `lw.MainWindow == nil` 时按**可见**处理（单测里没有真实窗口）；否则用现有的 `lw.IsVisible()`（它已经把「最小化」也算作不可见）。统一封装为 `func (lw *LogWindow) windowVisible() bool`。

**`SetMaxLines(n)`：** 记录 `lw.maxLines = n`；若 `n > 0` 且当前账本行数超限，**立即执行一次截断**（与第 5 步同样的前缀删除 + 视口恢复逻辑）。把截断逻辑抽成一个内部方法 `func (lw *LogWindow) truncateIfNeeded(oldFirst, selS, selE int) (removedDisplayLines int, newSelS, newSelE int)`，供 `AppendText` 与 `SetMaxLines` 共用。

**`appendSink` 的处置（对规格书的一处显式偏离）：** 规格书说「保留现有 `appendSink` 测试缝」。但 `appendSink` 只能替换「写入」这一步，无法支撑截断与视口管理（那两步需要真实控件）。因此把缝下沉一层，改为 `LogWindow.edit editor`：生产环境是 `*walk.TextEdit`，测试环境是裸 Win32 `EDIT`。**`tray/logwindow_newline_test.go` 里的 `TestAppendTextNormalizesNewlines` 相应改为用 `newTestEdit` 造控件、用 `editGetText` 读回文本断言 CRLF**（断言语义不变：写进控件的必须是 CRLF）。

- [ ] **Step 1: 写失败的测试**

先改 `tray/logwindow_newline_test.go` 的 `TestAppendTextNormalizesNewlines`（用 `editor` 缝），再新建 `tray/logwindow_scroll_test.go`：

```go
package tray

import (
	"strings"
	"testing"
)

// newTestLogWindow 造一个不带真实窗口、只有 EDIT 控件的 LogWindow。
func newTestLogWindow(t *testing.T, maxLines int) *LogWindow {
	t.Helper()
	return &LogWindow{edit: newTestEdit(t, true), maxLines: maxLines}
}

func TestAppendFollowsBottom(t *testing.T) {
	lw := newTestLogWindow(t, 0)
	for i := 0; i < 200; i++ {
		lw.AppendText("2026/11/05 12:00:00 a log line\r\n")
	}
	if !editIsAtBottom(lw.edit) {
		t.Error("追加后视口应自动跟随到底部")
	}
}

func TestAppendKeepsViewportWhenUserScrolledUp(t *testing.T) {
	lw := newTestLogWindow(t, 0)
	for i := 0; i < 200; i++ {
		lw.AppendText("2026/11/05 12:00:00 a log line\r\n")
	}
	editScrollToBottom(lw.edit)
	editScrollLines(lw.edit, -10)
	before := editFirstVisibleLine(lw.edit)
	topBefore := editGetLineText(lw.edit, before)

	lw.AppendText("2026/11/05 12:01:00 a newer log line\r\n")
	after := editFirstVisibleLine(lw.edit)
	if after != before {
		t.Errorf("用户上滚后追加不应移动视口：before=%d after=%d", before, after)
	}
	if got := editGetLineText(lw.edit, after); got != topBefore {
		t.Errorf("视口内容应保持不变：before=%q after=%q", topBefore, got)
	}
}

func TestAppendResumesFollowAfterScrollBackToBottom(t *testing.T) {
	lw := newTestLogWindow(t, 0)
	for i := 0; i < 200; i++ {
		lw.AppendText("2026/11/05 12:00:00 a log line\r\n")
	}
	editScrollLines(lw.edit, -10)
	editScrollToBottom(lw.edit)

	lw.AppendText("2026/11/05 12:01:00 a newer log line\r\n")
	if !editIsAtBottom(lw.edit) {
		t.Error("用户滚回底部后应恢复跟随")
	}
}

func TestAppendScrollsToBottomWhenWindowHidden(t *testing.T) {
	lw := newTestLogWindow(t, 0)
	for i := 0; i < 200; i++ {
		lw.AppendText("2026/11/05 12:00:00 a log line\r\n")
	}
	editScrollLines(lw.edit, -30)
	// 窗口隐藏（或最小化）：用户看不到内容，视口位置没有保留价值，
	// 下次打开应直接看到最新日志。
	lw.visibleFn = func() bool { return false }
	lw.AppendText("2026/11/05 12:01:00 a newer log line\r\n")
	if !editIsAtBottom(lw.edit) {
		t.Error("窗口隐藏时追加应把视口滚到底部")
	}
}

func TestAppendPreservesUserSelection(t *testing.T) {
	lw := newTestLogWindow(t, 0)
	lw.AppendText("2026/11/05 12:00:00 first line\r\n")
	lw.AppendText("2026/11/05 12:00:01 second line\r\n")
	editSetSelection(lw.edit, 5, 12)
	s, e := editGetSelection(lw.edit)

	lw.AppendText("2026/11/05 12:00:02 third line\r\n")
	s2, e2 := editGetSelection(lw.edit)
	if s2 != s || e2 != e {
		t.Errorf("追加不应改变用户选区：(%d,%d) -> (%d,%d)", s, e, s2, e2)
	}
}

func TestTruncationDropsOldestAndKeepsNewest(t *testing.T) {
	lw := newTestLogWindow(t, 20)
	// 每条日志带序号：文本完全相同时，截断后剩余内容与被丢弃内容无法区分，
	// "最旧的应被丢弃" 这条断言会恒真。
	for i := 0; i < 40; i++ {
		lw.AppendText(fmt.Sprintf("2026/11/05 12:00:00 line %03d\r\n", i))
	}
	lw.AppendText("2026/11/05 12:09:00 NEWEST\r\n")

	text := editGetText(lw.edit)
	if !strings.Contains(text, "NEWEST") {
		t.Error("最新的日志必须仍在控件里")
	}
	if strings.Contains(text, "line 000") {
		t.Error("最旧的日志应已被丢弃")
	}
	if !strings.Contains(text, "line 039") {
		t.Error("次新的日志应仍在控件里")
	}
	if got := editTextLength(lw.edit); got != lw.led.totalUTF16() {
		t.Errorf("控件文本长度 %d 应等于账本累计长度 %d", got, lw.led.totalUTF16())
	}
	if lw.led.lines > 20 {
		t.Errorf("截断后行数 %d 应不超过上限 20", lw.led.lines)
	}
}

func TestTruncationKeepsSameContentAtTop(t *testing.T) {
	lw := newTestLogWindow(t, 20)
	for i := 0; i < 40; i++ {
		lw.AppendText("2026/11/05 12:00:00 line\r\n")
	}
	editScrollToBottom(lw.edit)
	editScrollLines(lw.edit, -5)
	before := editFirstVisibleLine(lw.edit)
	topBefore := editGetLineText(lw.edit, before)

	lw.AppendText("2026/11/05 12:09:00 NEWEST\r\n")
	after := editFirstVisibleLine(lw.edit)
	if got := editGetLineText(lw.edit, after); got != topBefore {
		t.Errorf("截断后视口应停在同一段内容：before=%q after=%q", topBefore, got)
	}
}

func TestSetMaxLinesTruncatesImmediately(t *testing.T) {
	lw := newTestLogWindow(t, 0)
	for i := 0; i < 100; i++ {
		lw.AppendText("2026/11/05 12:00:00 line\r\n")
	}
	lw.SetMaxLines(10)
	if lw.led.lines > 10 {
		t.Errorf("SetMaxLines 后行数 %d 应不超过 10", lw.led.lines)
	}
	if got := editTextLength(lw.edit); got != lw.led.totalUTF16() {
		t.Errorf("控件长度 %d 应等于账本长度 %d", got, lw.led.totalUTF16())
	}
}

func TestAppendWithEmojiKeepsUtf16Accounting(t *testing.T) {
	lw := newTestLogWindow(t, 4)
	lw.AppendText("2026/11/05 12:00:00 😀😀 one\r\n")
	lw.AppendText("2026/11/05 12:00:01 😀 two\r\n")
	lw.AppendText("2026/11/05 12:00:02 three\r\n")
	lw.AppendText("2026/11/05 12:00:03 four\r\n")
	lw.AppendText("2026/11/05 12:00:04 five\r\n")

	if got := editTextLength(lw.edit); got != lw.led.totalUTF16() {
		t.Errorf("含 emoji 时控件长度 %d 应等于账本长度 %d", got, lw.led.totalUTF16())
	}
}
```

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test ./tray/... -v`
Expected: FAIL —— 编译错误（`LogWindow` 无 `edit`/`led` 字段、`SetMaxLines` 未定义），或断言失败。

- [ ] **Step 3: 实现**

改 `tray/logwindow.go`：
- `ShowLogWindow` 换用 `NewTextEditWithStyle(ml, win.WS_VSCROLL)`、`te.SetMaxLength(4294967295)`、`lw.edit = te`。
- `AppendText` 按上面 7 步重写；把第 5 步抽成 `truncateIfNeeded`。
- 新增 `SetMaxLines`、`windowVisible`、`visibleFn` 字段。
- 新增 `SetMaxLines`。
- `toCRLF` 保持本地实现但**改为委托 `logfile.ToCRLF`**（`tray` 依赖 `logfile` 无环），保证 CRLF 规范化只有一份实现。
- 删除 `appendSink` 字段与 `appendTo` 方法（改由 `editor` 缝承担），同步修改 `tray/logwindow_newline_test.go`。

- [ ] **Step 4: 运行测试，确认通过**

Run: `go test ./tray/... -v`
Expected: PASS。特别确认 `TestAppendKeepsViewportWhenUserScrolledUp` 与 `TestTruncationKeepsSameContentAtTop` 通过——它们分别锁住「暂停跟随」与「截断后视口不错位」。

- [ ] **Step 5: 提交**

```bash
git add tray/
git commit -m "feat: add log window scrolling, follow and truncation"
```

---

### Task 6: `main` 包 —— 窗口与文件双出口接线

**Files:**
- Modify: `main.go`
- Modify: `main_test.go`（`applyReload` 调用点）
- Create: `main_log_test.go`

**Interfaces:**
- Consumes: `config.LogConfig`（Task 2）、`logfile.Writer` / `logfile.ToCRLF` / `logfile.StartupMarker` / `logfile.DefaultPath`（Task 1）、`tray.LogWindow.AppendText` / `SetMaxLines`（Task 5）。
- Produces:
  - `type logWindow interface { AppendText(text string); SetMaxLines(n int) }` —— `*tray.LogWindow` 天然满足；`main` 的测试用假窗口实现它
  - `type logSink struct { win logWindow; file *logfile.Writer; path string }`
  - `func (s *logSink) Write(p []byte) (int, error)` —— 实现 `io.Writer`
  - `func (s *logSink) Apply(cfg config.LogConfig)` —— 热重载推送
  - `func (s *logSink) Close() error`
  - `func applyReload(newCfg *config.Config, reg *limiter.Registry, h *handler.ProxyHandler, sink *logSink)` —— 新增第 4 个参数

**决定与算法:**

- `main` 里 `log.SetOutput(sink)`，`sink.win = logWin`、`sink.file = 启动时按配置打开的 writer`。
- `sink.Write(p)`：
  1. `if s.win != nil { s.win.AppendText(string(p)) }`（窗口侧自己做 CRLF 规范化与截断）。
  2. `if s.file != nil { if _, err := s.file.Write([]byte(logfile.ToCRLF(string(p)))); err != nil { ... } }`（**文件侧独立做一次 CRLF 规范化**；不能用 `io.MultiWriter` 把两者串起来，否则文件也会被窗口的截断逻辑截断）。
  3. 文件写失败时：**禁止调用 `log.Printf`**（死锁）。改为把告警直接写进窗口控件：`s.win.AppendText("warn: log file write failed: " + err.Error() + "\n")`，并把 `s.file` 置为 `nil`（放弃文件日志，避免每条日志都刷一次错误）。`Write` 本身返回 `len(p), nil`（日志写失败不应当让 `log` 包报错）。
- `sink.Apply(cfg config.LogConfig)`（热重载）：
  - `if s.win != nil { s.win.SetMaxLines(cfg.MaxLines) }`
  - 文件：`cfg.LogToFile == true` → 若 `s.file == nil` 则按 `s.path`（为空时先用 `logfile.DefaultPath()` 解析并记下）打开 `logfile.New(path, int64(cfg.MaxFileMB)*1024*1024, cfg.KeepFiles)`；若 `s.file != nil` 则 `s.file.SetLimits(...)`。
    `cfg.LogToFile == false` → 若 `s.file != nil` 则 `s.file.Close()` 并置 `nil`。
  - 打开失败**只降级**（`s.file = nil`），**不得调用 `log.Printf`**（`Apply` 可能在持锁路径上被调用；且热重载 goroutine 里用 `log.Printf` 是安全的，但为了一致性，失败信息同样只写窗口）。
- 启动顺序（在 `log.SetOutput(sink)` 之后立刻做）：
  1. `sink := &logSink{win: logWin}`；
  2. `sink.win.SetMaxLines(conf.Log.MaxLines)`；
  3. 若 `conf.Log.LogToFile`：`path, err := logfile.DefaultPath()`；`w, err := logfile.New(path, int64(conf.Log.MaxFileMB)*1024*1024, conf.Log.KeepFiles)`；成功后 `w.Write([]byte(logfile.StartupMarker(time.Now())))`，再 `sink.file = w`、`sink.path = path`。
  4. 失败时把原因写进窗口：`logWin.AppendText("warn: log file disabled: " + err.Error() + "\n")`（此时 `log.SetOutput` 已指向 sink，用 `log.Printf` 也可以，但为统一用窗口写法）。
  5. `log.SetOutput(sink)`。
- 退出：`OnExit` 回调里 `sink.Close()`（关闭文件），再 `os.Exit(0)`。
- `applyReload` 增加第 4 参 `sink *logSink`，函数体末尾调用 `sink.Apply(newCfg.Log)`；**`sink` 为 nil 时跳过**（`(*logSink)(nil).Apply(...)` 必须是安全的空操作）。
- `main_test.go` 中 `TestApplyReload_KeepsWindowHistoryAcrossReload` 的调用改为 `applyReload(cfg, reg, h, nil)`。

- [ ] **Step 1: 写失败的测试**

新建 `main_log_test.go`：

```go
package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/gjj2828/TinyProxyAPI/config"
	"github.com/gjj2828/TinyProxyAPI/logfile"
)

type fakeLogWindow struct {
	texts    []string
	maxLines []int
}

func (f *fakeLogWindow) AppendText(t string) { f.texts = append(f.texts, t) }
func (f *fakeLogWindow) SetMaxLines(n int)   { f.maxLines = append(f.maxLines, n) }

func newTestSink(t *testing.T) (*logSink, *fakeLogWindow, string) {
	t.Helper()
	dir := t.TempDir()
	path := filepath.Join(dir, "tinyproxyapi.log")
	w, err := logfile.New(path, 1<<20, 3)
	if err != nil { t.Fatal(err) }
	fw := &fakeLogWindow{}
	return &logSink{win: fw, file: w, path: path}, fw, path
}

func TestLogSinkWritesToWindowAndFile(t *testing.T) {
	sink, win, path := newTestSink(t)
	defer sink.Close()

	if _, err := sink.Write([]byte("hello\n")); err != nil { t.Fatal(err) }
	if len(win.texts) != 1 || win.texts[0] != "hello\n" {
		t.Errorf("窗口应收到原始文本，实际 %q", win.texts)
	}
	data, err := os.ReadFile(path)
	if err != nil { t.Fatal(err) }
	if string(data) != "hello\r\n" {
		t.Errorf("文件应收到 CRLF 文本，实际 %q", data)
	}
}

func TestLogSinkFileFailureFallsBackToWindowOnly(t *testing.T) {
	sink, win, _ := newTestSink(t)
	sink.file.Close() // 让后续写入失败

	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := sink.Write([]byte("still alive\n")); err != nil {
			t.Errorf("文件写失败不应让 Write 返回错误: %v", err)
		}
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("Write 挂住了——失败上报很可能走了 log 包（死锁）")
	}
	if sink.file != nil {
		t.Error("文件写失败后应放弃文件日志")
	}
	if !strings.Contains(strings.Join(win.texts, ""), "log file write failed") {
		t.Errorf("应向窗口报告文件写失败，实际 %q", win.texts)
	}
}

func TestLogSinkApplyDisablesFile(t *testing.T) {
	sink, win, path := newTestSink(t)
	sink.Apply(config.LogConfig{MaxLines: 50, LogToFile: false, MaxFileMB: 1, KeepFiles: 3})
	if sink.file != nil { t.Error("log_to_file=false 后文件应被关闭") }
	if len(win.maxLines) != 1 || win.maxLines[0] != 50 {
		t.Errorf("Apply 应把新上限推给窗口，实际 %v", win.maxLines)
	}
	if _, err := os.Stat(path); err != nil { t.Errorf("原日志文件不应被删除: %v", err) }
}

func TestLogSinkApplyReopensFile(t *testing.T) {
	sink, _, _ := newTestSink(t)
	sink.Apply(config.LogConfig{MaxLines: 50, LogToFile: false, MaxFileMB: 1, KeepFiles: 3})
	sink.Apply(config.LogConfig{MaxLines: 50, LogToFile: true, MaxFileMB: 1, KeepFiles: 3})
	if sink.file == nil { t.Error("log_to_file=true 时应重新打开文件") }
	sink.Close()
}
```

（记得补 `time` 的 import。）

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test . -v -run TestLogSink`
Expected: FAIL —— 编译错误 `undefined: logSink` / `undefined: logfile`。

- [ ] **Step 3: 实现**

改 `main.go`：新增 `logWindow` 接口、`logSink` 及其方法；按上面的启动顺序装配；`applyReload` 加参数并在末尾调用 `sink.Apply(newCfg.Log)`；`OnExit` 里 `sink.Close()`。删除旧的 `logWriter` 类型（由 `logSink` 取代）。

改 `main_test.go`：`applyReload(cfg, reg, h)` → `applyReload(cfg, reg, h, nil)`。

- [ ] **Step 4: 运行测试，确认通过**

Run: `go test ./... -v`
Expected: 全部 PASS。注意 `TestLogSinkFileFailureFallsBackToWindowOnly` 必须在 5 秒内返回——它就是「不能在 `Write` 里调 `log.*`」这条死锁风险的回归防线。

- [ ] **Step 5: 提交**

```bash
git add main.go main_test.go main_log_test.go
git commit -m "feat: write logs to rotating file alongside log window"
```

---

### Task 7: 文档 —— 配置示例与 README

**Files:**
- Modify: `config.toml.example`（末尾追加 `[log]` 段）
- Modify: `README.md`、`README_EN.md`

**Interfaces:**
- Consumes: Task 2 定下的键名与默认值。
- Produces: 无代码接口。

**决定与内容:**

- `config.toml.example` **末尾**追加（`allowed_keys` 已在文件最前，符合「顶层 key 必须在所有 `[table]` 之前」的约束）：

```toml
# 日志窗口与日志文件的设置
[log]
# 窗口保留的最大日志条数；超限时丢弃最旧的一半。0 表示不限制
max_lines = 1000
# 是否把日志写入磁盘文件（默认写入 ~/.tinyproxyapi/logs/tinyproxyapi.log）
log_to_file = true
# 单个日志文件的大小上限（MB）；超过则轮转
max_file_mb = 1
# 保留的日志文件份数（含当前文件）；磁盘占用上界 = keep_files × max_file_mb
keep_files = 3
```

- `README.md`：在「### 平台限流（RPM）」小节**之后**新增「### 日志窗口与日志文件」小节，说明：日志窗口默认保留最近 1000 条、可配置；日志窗口支持滚动并自动跟随底部；日志文件按体积轮转、默认单文件 1MB 保留 3 份、跨重启保留；并列出上面四个键与默认值（用表格）。
- `README_EN.md`：同一位置新增对应英文小节（键名与默认值必须与中文版一致）。
- 两个 README 的「## 项目结构」列表里补上 `logfile/` 包（职责一句话：日志文件轮转写入）。

- [ ] **Step 1: 改 `config.toml.example`**

追加上面的 `[log]` 段。**注意**：`config.toml.example` 是 UTF-8 中文文件，编辑时保持 UTF-8 无 BOM，不要用会改编码的工具重写整个文件。

- [ ] **Step 2: 验证示例配置能被解析**

在 `config/logconfig_test.go` 里补一条测试：用 `filepath.Join("..", "config.toml.example")` 读取仓库根目录的示例配置，用 `config.LoadConfig` 解析，断言 `cfg.Log.MaxLines == 1000` 且 `cfg.Log.LogToFile == true` 且 `cfg.Log.MaxFileMB == 1` 且 `cfg.Log.KeepFiles == 3`。这样示例文件与解析器不会漂移。

Run: `go test ./config/... -v`
Expected: PASS。

- [ ] **Step 3: 改两个 README**

按上面要求新增小节与项目结构条目。

- [ ] **Step 4: 全量验证**

Run: `go build ./... && go vet ./... && go test ./...`
Expected: 全部通过、无 vet 告警。

- [ ] **Step 5: 提交**

```bash
git add config.toml.example README.md README_EN.md config/
git commit -m "docs: document log window and log file settings"
```

---

## 完成后的验证清单

- [ ] `go build ./...` 通过。
- [ ] `go vet ./...` 无告警。
- [ ] `go test ./...` 全绿。
- [ ] `go test ./tray/... -v` 中 `TestEditScrollInfoRequiresVScroll` 通过（证明 `WS_VSCROLL` 是必需的，且去掉它测试会失败）。
- [ ] `go test ./tray/... -v` 中 `TestAppendKeepsViewportWhenUserScrolledUp` 通过（证明暂停跟随有效）。
- [ ] `go test ./tray/... -v` 中 `TestEditSetLimitTextAllowsMoreThanDefaultLimit` 通过（证明 30000 字符上限已解除）。
- [ ] `go test ./logfile/... -v` 中 `TestWriterKeepsAtMostKeepFiles` 通过（证明磁盘占用有硬上界）。
- [ ] `go test . -v` 中 `TestLogSinkFileFailureFallsBackToWindowOnly` 通过（证明文件写失败不会死锁、不影响代理运行）。
- [ ] 手动冒烟：构建并运行 `TinyProxyAPI.exe`，打开日志窗口，确认①有垂直滚动条；②日志超过一屏后最新日志可见；③向上滚动后新日志不抢视口；④滚回底部后恢复跟随；⑤`~/.tinyproxyapi/logs/tinyproxyapi.log` 里有启动标记与历史日志。
- [ ] 手动冒烟：把 `config.toml` 的 `[log].max_lines` 改成 `10` 并保存，确认热重载后窗口立刻只剩最近若干条，且日志文件仍保留完整历史。
