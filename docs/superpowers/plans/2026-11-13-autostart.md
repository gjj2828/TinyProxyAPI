# 开机自启动 Implementation Plan

> **For agentic workers:** REQUIRED SUB-SKILL: Use subagent-driven-development (recommended) or executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 让 TinyProxyAPI 支持「开机自启动」（托盘可勾选项，状态存于 Windows 注册表 `HKCU\...\Run`），并顺带修掉「端口被占用却假装在跑」的假运行状态。

**Architecture:** 新增顶层包 `autostart`，只负责注册表读写与命令行拼装，不读环境变量、不写日志；「本实例是否参与、用哪个值名」由 `main` 按 spec §5.7 的表算好后传进去。托盘新增「开机自启动」可勾选项，点击即写/删注册表值；启动时读一次注册表决定勾选框初值，并按 spec §5.6 做一次自愈校正。端口监听从 `http.ListenAndServe` 前移为启动流程里的 `net.Listen`，绑不上就弹模态框 + 写日志文件 + 退出，且发生在创建托盘之前。

**Tech Stack:** Go 1.26.5（仅 Windows）、`golang.org/x/sys/windows/registry`（当前是 indirect，用到后 `go mod tidy` 变直接依赖）、`github.com/lxn/walk`（托盘菜单）、标准库 `testing`。

**Spec:** `docs/superpowers/specs/2026-11-12-autostart-design.md` —— 计划里的每个决定都出自它，实施时以 spec 为准。

## Global Constraints

- 平台：仅 Windows。CI 只跑 `windows-latest`（`.github/workflows/ci.yml`）。
- Go 1.26.5。依赖只允许新增 `golang.org/x/sys`（已在 `go.mod`，`v0.13.0`，用后变直接依赖）；**不引入任何新的第三方模块**。
- 注释与文档用中文；commit message 用 Conventional Commits 英文（`feat` / `fix` / `docs` / `test` / `chore`）。
- **程序绝不写回 `config.toml`**（用户手工维护，含注释）。本特性不新增任何 `config.toml` 配置项，也不新增 `state.json` 字段。
- 注册表是开机自启状态的**唯一真相**；**热重载路径绝不写注册表**。
- 所有注册表单测必须注入自建测试键（`HKCU\Software\TinyProxyAPI-Test\<随机>`），**绝不碰用户真实的 `HKCU\Software\Microsoft\Windows\CurrentVersion\Run`**。
- 日志双出口：日志窗口 + 日志文件（`logfile` 包）。窗口写入走 `logWin.AppendText`，文件写入走 `log` 包。
- **死锁红线**：`logSink.Write` 内部禁止调用任何 `log.*`；托盘回调里写日志用 `log.Printf`（它会同时进窗口与文件）或 `logWin.AppendText`，二者都不在 `Write` 内部，安全。
- 开发与验收在 worktree `<repo>/.worktrees/<name>` 中进行；worktree 实例用端口 `:3179`、用 `TINYPROXYAPI_HOME=%TEMP%\tinyproxyapi\<name>` 隔离 state 与日志；**不得中断日常在用的主实例（`:3178`）**。
- 验收前把主工作区的 `config.toml` 拷到 worktree 根目录，只改 `[server]` 的 `addr` 为 `:3179`，且用显式 UTF-8 读写（不要用 `Get-Content`/`Set-Content` 管道）。

## Review Focus

以下五条是 spec 提到了、但最容易在实现中被漏掉的失败模式。每条都已在对应 Task 里钉了测试。

1. **用户用 `-config` 指向别处的配置启动** → 自启动命令必须带 `--config "<绝对路径>"`，否则开机后静默加载了另一份配置（平台和 key 都不对，却不报错）。测试：Task 2 的 `TestCommand_AppendsConfigFlagWhenConfigOutsideExeDir`。
2. **exe 路径含空格** → 注册表里的命令行必须把 exe 路径整体加双引号，否则 Windows 按空格截断，开机时静默不启动。测试：Task 2 的 `TestCommand_QuotesExePathWithSpaces`。
3. **用户在任务管理器「启动」里手工关掉了开机自启** → 程序运行期间不得把它悄悄写回来；热重载路径绝不能碰注册表。测试：Task 6 的 `TestReloadPathNeverWritesRegistry`（源码级断言）。
4. **隔离实例（worktree）与主实例共用同一个 Run 值名** → 会互相覆盖，主实例的自启项被指到临时产物上。测试：Task 3 的 `TestResolveAutostartPlan_Table`（四种组合全表覆盖）+ Task 7 的人工验收第 7/8 条。
5. **exe 被挪走/改名后自愈** → 旧目标 exe 已不存在时必须自动改写回当前路径；但旧目标 exe **仍然存在**（开发产物）时**绝不能改写**，否则会劫持用户自己的开机自启项。测试：Task 2 的 `TestRepair_*` 三条。

---

### Task 1: 准备 worktree

**Files:**
- 无（只建目录与分支）

**Interfaces:**
- Consumes: 无
- Produces: worktree 目录 `<repo>/.worktrees/autostart`，分支 `feature/autostart`；后续所有 Task 都在该目录下执行。

- [ ] **Step 1: 用 using-git-worktrees skill 创建 worktree**

调用 `using-git-worktrees` skill，按它的流程在 `<repo>/.worktrees/autostart` 建 worktree（分支名 `feature/autostart`）。若 skill 要求确认目录名，用 `autostart`。

- [ ] **Step 2: 把 spec 与 plan 带进 worktree**

```bash
cd D:\Documents\Projects\TinyProxyAPI\.worktrees\autostart
git log --oneline -3
```

确认 `docs/superpowers/specs/2026-11-12-autostart-design.md` 与 `docs/superpowers/plans/2026-11-13-autostart.md` 存在（它们在主分支上已提交，worktree 检出后应自动带上）。若不存在，从主工作区 checkout：

```bash
git checkout main -- docs/superpowers
```

- [ ] **Step 3: 确认主实例在跑、worktree 端口空闲**

```powershell
netstat -ano | findstr :3178
netstat -ano | findstr :3179
```

`:3178` 被占用是正常的（主实例）。`:3179` 必须无输出——有输出就换端口。

- [ ] **Step 4: 记下本 Task 的起点**

后续 Task 的所有命令都假定当前目录是 `D:\Documents\Projects\TinyProxyAPI\.worktrees\autostart`。

---

### Task 2: `autostart` 包 —— 命令行拼装、注册表读写、自愈判定

**Files:**
- Create: `autostart/autostart.go`
- Create: `autostart/autostart_test.go`
- Modify: `go.mod`（`golang.org/x/sys` 从 indirect 变直接依赖）、`go.sum`

**Interfaces:**
- Consumes: 无
- Produces（后续 Task 依赖的全部符号）：

```go
package autostart

const DefaultValueName = "TinyProxyAPI"

// SetValueName 设置 Run 键下的值名（隔离实例用）。空字符串忽略。
func SetValueName(name string)
// ValueName 返回当前使用的值名。
func ValueName() string
// Command 按 spec §5.1 拼出应当写入 Run 键的命令行。纯函数，不碰注册表。
func Command(exePath, configPath string) string
// Current 读出 Run 键下的当前值；值不存在时返回 ""，nil。
func Current() (string, error)
// Enabled 返回是否已启用；键或值不存在时返回 false, nil。
func Enabled() (bool, error)
// Set 写入命令行；cmd 为空串表示删除该值（删除幂等）。
func Set(cmd string) error

type RepairStatus int
const (
    RepairNotNeeded RepairStatus = iota // 没有该值，或已指向当前 exe
    RepairRepaired                      // 旧目标 exe 不存在，已改写
    RepairKept                          // 旧目标 exe 仍存在但不是当前 exe，故意不改写
)

// Repair 按 spec §5.6 做一次自愈校正。
func Repair(cmd string) (RepairStatus, error)
```

包内可注入变量（**不导出**，默认值是真实的 Run 键与 `TinyProxyAPI`；单测覆盖它们）：

```go
var (
    runKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`
    valueName  = DefaultValueName
)
```

- [ ] **Step 1: 写失败测试 —— 命令行拼装**

Create `autostart/autostart_test.go`：

```go
package autostart

import (
	"strings"
	"testing"
)

// TestCommand_DefaultConfigPathOnlyQuotesExe 默认情形（config.toml 在 exe 旁边）：
// 命令行只有带引号的 exe 路径，不带 --config。
func TestCommand_DefaultConfigPathOnlyQuotesExe(t *testing.T) {
	got := Command(`D:\App\TinyProxyAPI.exe`, `D:\App\config.toml`)
	want := `"D:\App\TinyProxyAPI.exe"`
	if got != want {
		t.Errorf("默认情形命令行 = %q, want %q", got, want)
	}
}

// TestCommand_AppendsConfigFlagWhenConfigOutsideExeDir 配置在别处时必须带
// --config，否则开机后静默加载了另一份配置（Review Focus 1）。
func TestCommand_AppendsConfigFlagWhenConfigOutsideExeDir(t *testing.T) {
	got := Command(`D:\App\TinyProxyAPI.exe`, `D:\other\config.toml`)
	want := `"D:\App\TinyProxyAPI.exe" --config "D:\other\config.toml"`
	if got != want {
		t.Errorf("命令行 = %q, want %q", got, want)
	}
}

// TestCommand_DefaultCaseInsensitive 路径大小写不同但指向同一文件时，
// 仍判定为默认情形（Windows 上 D:\A 与 d:\a 是同一个文件）。
func TestCommand_DefaultCaseInsensitive(t *testing.T) {
	got := Command(`D:\App\TinyProxyAPI.exe`, `d:\app\config.toml`)
	if strings.Contains(got, "--config") {
		t.Errorf("同一文件的大小写差异不应触发 --config，实际 %q", got)
	}
}

// TestCommand_QuotesExePathWithSpaces 路径含空格时必须整体加双引号，
// 否则 Windows 按空格截断命令行，开机静默不启动（Review Focus 2）。
func TestCommand_QuotesExePathWithSpaces(t *testing.T) {
	got := Command(`D:\My App\TinyProxyAPI.exe`, `D:\My App\config.toml`)
	if !strings.HasPrefix(got, `"D:\My App\TinyProxyAPI.exe"`) {
		t.Errorf("exe 路径应整体加引号，实际 %q", got)
	}
	if strings.Contains(got, "--config") {
		t.Errorf("同目录下的 config.toml 不应触发 --config，实际 %q", got)
	}
}

// TestCommand_EmptyConfigPath 只有 exe 路径。
func TestCommand_EmptyConfigPath(t *testing.T) {
	got := Command(`D:\App\TinyProxyAPI.exe`, "")
	if got != `"D:\App\TinyProxyAPI.exe"` {
		t.Errorf("空 configPath 时命令行 = %q", got)
	}
}
```

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test ./autostart/ -v`
Expected: FAIL —— `undefined: Command`（编译错误）。

- [ ] **Step 3: 实现 `autostart/autostart.go` 的纯函数部分**

```go
// Package autostart 管理「开机自启动」。
//
// 机制是 Windows 惯用的当前用户 Run 键：
//
//	HKCU\Software\Microsoft\Windows\CurrentVersion\Run
//	└─ TinyProxyAPI = "\"D:\path\to\TinyProxyAPI.exe\""
//
// 用 HKCU 而非 HKLM：不需要管理员权限，改动只影响当前用户。
//
// 本包只管注册表读写与命令行拼装：不读环境变量、不写日志、不碰配置���。
// 「本实例是否参与开机自启、用哪个值名」由调用方算好后通过
// SetValueName 传进来。
package autostart

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"golang.org/x/sys/windows/registry"
)

// DefaultValueName 是 Run 键下的默认值名。改这个名字等于换了一个开关，
// 旧的值会残留在注册表里，所以固定不变。
const DefaultValueName = "TinyProxyAPI"

// runKeyPath 是 HKCU 下的 Run 键路径；valueName 是其下的值名。
// 两者做成包内变量：单测注入自建子键，绝不碰用户真实的 Run 键。
var (
	runKeyPath = `Software\Microsoft\Windows\CurrentVersion\Run`
	valueName  = DefaultValueName
)

// SetValueName 设置 Run 键下的值名。空字符串被忽略（保持原值）。
func SetValueName(name string) {
	if name != "" {
		valueName = name
	}
}

// ValueName 返回当前使用的值名。
func ValueName() string { return valueName }

// Command 按 spec §5.1 拼出应当写入 Run 键的命令行。纯函数，不碰注册表。
//
// configPath 等于 exe 目录下的 config.toml（默认情形）时只写 exe 路径；
// 否则追加 --config "<绝对路径>"。比较时先 filepath.Clean，且不区分大小写
// （Windows 上 D:\A 与 d:\a 是同一个文件）。
func Command(exePath, configPath string) string {
	exe := filepath.Clean(exePath)
	quoted := `"` + exe + `"`
	if configPath == "" {
		return quoted
	}
	if samePath(filepath.Join(filepath.Dir(exe), "config.toml"), configPath) {
		return quoted
	}
	return quoted + ` --config "` + filepath.Clean(configPath) + `"`
}

// samePath 判断两个路径是否指向同一个文件（Clean 后不区分大小写比较）。
func samePath(a, b string) bool {
	return strings.EqualFold(filepath.Clean(a), filepath.Clean(b))
}
```

- [ ] **Step 4: 运行测试，确认通过**

Run: `go test ./autostart/ -v`
Expected: PASS（5 个用例全绿）。

- [ ] **Step 5: 写失败测试 —— 注册表读写（注入测试键）**

追加到 `autostart/autostart_test.go`：

```go
// useTestRegistry 把包内的键路径与值名换成自建测试键，并在测试结束后清理。
// 绝不碰用户真实的 Run 键。
func useTestRegistry(t *testing.T) {
	t.Helper()
	origPath, origName := runKeyPath, valueName
	runKeyPath = `Software\TinyProxyAPI-Test\` + strconv.FormatInt(time.Now().UnixNano(), 36)
	valueName = "TinyProxyAPI-Test-Value"
	t.Cleanup(func() {
		registry.DeleteKey(registry.CURRENT_USER, runKeyPath)
		// 父目录也一并删掉，免得留下空壳。
		registry.DeleteKey(registry.CURRENT_USER, `Software\TinyProxyAPI-Test`)
		runKeyPath, valueName = origPath, origName
	})
}

// TestEnabled_KeyMissingReturnsFalseNil 键不存在时返回 false, nil 而不是错误。
func TestEnabled_KeyMissingReturnsFalseNil(t *testing.T) {
	useTestRegistry(t)
	enabled, err := Enabled()
	if err != nil {
		t.Fatalf("键不存在不应返回错误，实际 %v", err)
	}
	if enabled {
		t.Error("键不存在时 Enabled 应为 false")
	}
}

// TestSetAndCurrent 写入后 Current 读回同一个值。
func TestSetAndCurrent(t *testing.T) {
	useTestRegistry(t)
	cmd := Command(`D:\App\TinyProxyAPI.exe`, `D:\App\config.toml`)
	if err := Set(cmd); err != nil {
		t.Fatalf("Set 失败: %v", err)
	}
	got, err := Current()
	if err != nil {
		t.Fatalf("Current 失败: %v", err)
	}
	if got != cmd {
		t.Errorf("Current = %q, want %q", got, cmd)
	}
	enabled, err := Enabled()
	if err != nil || !enabled {
		t.Errorf("写入后 Enabled 应为 true，实际 %v, %v", enabled, err)
	}
}

// TestSetEmptyDeletesValue 空串表示删除；重复删除幂等，不报错。
func TestSetEmptyDeletesValue(t *testing.T) {
	useTestRegistry(t)
	if err := Set(Command(`D:\App\TinyProxyAPI.exe`, ``)); err != nil {
		t.Fatalf("首次 Set 失败: %v", err)
	}
	if err := Set(""); err != nil {
		t.Fatalf("删除失败: %v", err)
	}
	got, err := Current()
	if err != nil {
		t.Fatalf("Current 失败: %v", err)
	}
	if got != "" {
		t.Errorf("删除后 Current 应为空，实际 %q", got)
	}
	if err := Set(""); err != nil {
		t.Errorf("重复删除应幂等，实际报错 %v", err)
	}
}
```

同时在该文件补上 import：`strconv`、`time`、`golang.org/x/sys/windows/registry`。

- [ ] **Step 6: 运行测试，确认失败（编译错误：未定义 Set/Current/Enabled）**

Run: `go test ./autostart/ -v`
Expected: FAIL —— `undefined: Set` / `undefined: Current` / `undefined: Enabled`。

- [ ] **Step 7: 实现注册表读写**

追加到 `autostart/autostart.go`：

```go
// Current 读出 Run 键下的当前值。值不存在时返回空串与 nil。
func Current() (string, error) {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.QUERY_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("打开注册表 Run 键失败: %w", err)
	}
	defer k.Close()

	v, _, err := k.GetStringValue(valueName)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return "", nil
		}
		return "", fmt.Errorf("读取注册表 Run 键的值 %s 失败: %w", valueName, err)
	}
	return v, nil
}

// Enabled 返回开机自启是否处于启用状态。键或值不存在一律视为未启用。
func Enabled() (bool, error) {
	v, err := Current()
	if err != nil {
		return false, err
	}
	return v != "", nil
}

// Set 写入命令行；cmd 为空串表示删除该值。
// 删除是幂等的：键或值不存在都算成功。
func Set(cmd string) error {
	if cmd == "" {
		return deleteValue()
	}
	k, _, err := registry.CreateKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE|registry.QUERY_VALUE)
	if err != nil {
		return fmt.Errorf("创建注册表 Run 键失败: %w", err)
	}
	defer k.Close()

	if err := k.SetStringValue(valueName, cmd); err != nil {
		return fmt.Errorf("写入注册表 Run 键的值 %s 失败: %w", valueName, err)
	}
	return nil
}

// deleteValue 删除 Run 键里的值。键或值不存在都算成功（幂等）。
func deleteValue() error {
	k, err := registry.OpenKey(registry.CURRENT_USER, runKeyPath, registry.SET_VALUE)
	if err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("打开注册表 Run 键失败: %w", err)
	}
	defer k.Close()

	if err := k.DeleteValue(valueName); err != nil {
		if errors.Is(err, registry.ErrNotExist) {
			return nil
		}
		return fmt.Errorf("删除注册表 Run 键的值 %s 失败: %w", valueName, err)
	}
	return nil
}
```

- [ ] **Step 8: 运行测试，确认通过**

Run: `go test ./autostart/ -v`
Expected: PASS。

- [ ] **Step 9: 写失败测试 —— 自愈判定**

追加到 `autostart/autostart_test.go`：

```go
// TestRepair_NoValueDoesNotCreate 注册表里没有该值时不动它，也不凭空创建。
func TestRepair_NoValueDoesNotCreate(t *testing.T) {
	useTestRegistry(t)
	status, err := Repair(Command(`D:\App\TinyProxyAPI.exe`, ``))
	if err != nil {
		t.Fatalf("Repair 失败: %v", err)
	}
	if status != RepairNotNeeded {
		t.Errorf("未启用时应为 RepairNotNeeded，实际 %v", status)
	}
	got, _ := Current()
	if got != "" {
		t.Errorf("未启用时不应凭空创建值，实际 %q", got)
	}
}

// TestRepair_RewritesWhenOldExeMissing 旧目标 exe 不存在 → 改写（Review Focus 5）。
func TestRepair_RewritesWhenOldExeMissing(t *testing.T) {
	useTestRegistry(t)
	missing := filepath.Join(t.TempDir(), "gone", "TinyProxyAPI.exe")
	if err := Set(Command(missing, "")); err != nil {
		t.Fatalf("Set 失败: %v", err)
	}
	cmd := Command(`D:\App\TinyProxyAPI.exe`, ``)
	status, err := Repair(cmd)
	if err != nil {
		t.Fatalf("Repair 失败: %v", err)
	}
	if status != RepairRepaired {
		t.Errorf("旧目标不存在时应为 RepairRepaired，实际 %v", status)
	}
	got, _ := Current()
	if got != cmd {
		t.Errorf("改写后值 = %q, want %q", got, cmd)
	}
}

// TestRepair_KeepsWhenOldExeStillExists 旧目标 exe 仍存在（开发产物）→ 绝不改写。
func TestRepair_KeepsWhenOldExeStillExists(t *testing.T) {
	useTestRegistry(t)
	existing := filepath.Join(t.TempDir(), "TinyProxyAPI.exe")
	if err := os.WriteFile(existing, []byte("x"), 0o644); err != nil {
		t.Fatalf("准备旧 exe 失败: %v", err)
	}
	old := Command(existing, "")
	if err := Set(old); err != nil {
		t.Fatalf("Set 失败: %v", err)
	}
	status, err := Repair(Command(`D:\App\TinyProxyAPI.exe`, ``))
	if err != nil {
		t.Fatalf("Repair 失败: %v", err)
	}
	if status != RepairKept {
		t.Errorf("旧目标仍存在时应为 RepairKept，实际 %v", status)
	}
	got, _ := Current()
	if got != old {
		t.Errorf("旧目标仍存在时不得改写，实际 %q", got)
	}
}
```

补 import：`os`、`path/filepath`。

- [ ] **Step 10: 运行测试，确认失败**

Run: `go test ./autostart/ -v`
Expected: FAIL —— `undefined: Repair`。

- [ ] **Step 11: 实现 `Repair`**

追加到 `autostart/autostart.go`：

```go
// Repair 按 spec §5.6 做一次自愈校正，返回三态结果。
//
// 只在「旧目标 exe 已不存在」时改写：旧目标仍存在（哪怕不是当前 exe）时
// 故意不改写，避免劫持用户自己的开机自启项与开发产物。
// 注册表里没有该值时不凭空创建（用户没启用过自启）。
func Repair(cmd string) (RepairStatus, error) {
	cur, err := Current()
	if err != nil {
		return RepairNotNeeded, err
	}
	if cur == "" {
		return RepairNotNeeded, nil
	}

	oldExe := exeFromCommand(cur)
	if oldExe == "" {
		// 值解析不出 exe 路径：无从判断有效性，视为失效并改写。
		if err := Set(cmd); err != nil {
			return RepairNotNeeded, err
		}
		return RepairRepaired, nil
	}

	if _, statErr := os.Stat(oldExe); statErr == nil {
		// 旧目标仍存在：不改写。若它就是当前 exe，则无事可做。
		if samePath(oldExe, exeFromCommand(cmd)) {
			return RepairNotNeeded, nil
		}
		return RepairKept, nil
	}

	// 旧目标 exe 已不存在：真·失效，按当前 exe 与 config 重写整条命令。
	if err := Set(cmd); err != nil {
		return RepairNotNeeded, err
	}
	return RepairRepaired, nil
}

// exeFromCommand 从命令行里取出 exe 路径。
//
// 写入的命令行总是以带双引号的 exe 路径开头，因此取第一对双引号之间的内容；
// 没有引号时取第一个空格之前的内容。解析不出时返回空串。
func exeFromCommand(cmd string) string {
	s := strings.TrimSpace(cmd)
	if s == "" {
		return ""
	}
	if strings.HasPrefix(s, `"`) {
		if i := strings.Index(s[1:], `"`); i >= 0 {
			return s[1 : 1+i]
		}
		return ""
	}
	if i := strings.IndexAny(s, " \t"); i >= 0 {
		return s[:i]
	}
	return s
}
```

- [ ] **Step 12: 运行测试，确认通过**

Run: `go test ./autostart/ -v`
Expected: PASS（全部用例绿）。

- [ ] **Step 13: `go mod tidy` 让 x/sys 变成直接依赖**

```bash
go mod tidy
go test ./autostart/ -v
```

Expected: `go.mod` 里 `golang.org/x/sys v0.13.0` 出现在**直接** require 块里；测试仍全绿。

- [ ] **Step 14: Commit**

```bash
git add autostart/ go.mod go.sum
git commit -m "feat: add autostart package for registry-based startup entries"
```

---

### Task 3: `main` 侧 —— 实例参与规则与开关接线（可替换后端）

**Files:**
- Create: `main_autostart.go`
- Create: `main_autostart_test.go`

**Interfaces:**
- Consumes: `autostart.Command`、`autostart.Set`、`autostart.Current`、`autostart.Repair`、`autostart.RepairStatus`（Task 2）
- Produces:

```go
// autostartPlan 描述本实例在开机自启上的参与方式。
type autostartPlan struct {
	participate bool   // 是否参与（false → 托盘菜单项置灰）
	valueName   string // Run 键下的值名（participate 为 true 时有效）
	reason      string // 不参与的原因，写进日志窗口
}

// resolveAutostartPlan 按 spec §5.7 的表算出参与方式。
// home = TINYPROXYAPI_HOME 的值，name = TINYPROXYAPI_AUTOSTART_NAME 的值。
func resolveAutostartPlan(home, name string) autostartPlan

// autostartStore 是开机自启注册表操作的后端，便于单测替换。
type autostartStore interface {
	Current() (string, error)
	Set(cmd string) error
	Repair(cmd string) (autostart.RepairStatus, error)
}

// registryAutostart 是真实后端，委托给 autostart 包。
type registryAutostart struct{}

// setAutostart 写入/删除注册表值，返回写入后的实际状态。
// 写失败时返回 prev（调用方据此回滚菜单勾选框）并带上错误。
func setAutostart(store autostartStore, want bool, cmd string, prev bool) (bool, error)

// initAutostart 启动时读取注册表状态并做一次自愈校正，返回菜单勾选框初值。
func initAutostart(store autostartStore, cmd string) (bool, error)
```

- [ ] **Step 1: 写失败测试 —— 参与规则全表**

Create `main_autostart_test.go`：

```go
package main

import "testing"

// TestResolveAutostartPlan_Table 覆盖 spec §5.7 的四种组合（Review Focus 4）。
func TestResolveAutostartPlan_Table(t *testing.T) {
	cases := []struct {
		name        string
		home        string
		autoName    string
		wantPart    bool
		wantValue   string
		wantReason  bool
	}{
		{"主实例：两个变量都没设", "", "", true, "TinyProxyAPI", false},
		{"主实例：只设了自启名字", "", "TinyProxyAPI-dev", true, "TinyProxyAPI-dev", false},
		{"隔离实例：只设了 HOME", "C:\\tmp\\tp", "", false, "", true},
		{"隔离实例：两个都设", "C:\\tmp\\tp", "TinyProxyAPI-dev", true, "TinyProxyAPI-dev", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := resolveAutostartPlan(tc.home, tc.autoName)
			if got.participate != tc.wantPart {
				t.Errorf("participate = %v, want %v", got.participate, tc.wantPart)
			}
			if got.valueName != tc.wantValue {
				t.Errorf("valueName = %q, want %q", got.valueName, tc.wantValue)
			}
			if (got.reason != "") != tc.wantReason {
				t.Errorf("reason = %q, wantReason %v", got.reason, tc.wantReason)
			}
		})
	}
}
```

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test . -run TestResolveAutostartPlan -v`
Expected: FAIL —— `undefined: resolveAutostartPlan`。

- [ ] **Step 3: 实现 `main_autostart.go` 的规则部分**

```go
// main_autostart.go
// 开机自启的接线：参与规则、注册表后端、开关切换与启动时的自愈校正。
//
// 本文件不碰 UI：托盘菜单项在 tray 包里，注册表读写在 autostart 包里，
// 这里只负责把两者按 spec §5.7 的规则接起来。
package main

import (
	"strings"

	"github.com/gjj2828/TinyProxyAPI/autostart"
)

// 环境变量名：
//   - envHomeDir：非空表示本实例是隔离实例（worktree 验收、并行跑第二份）。
//   - envAutostartName：非空表示本实例参与开机自启，并作为 Run 键下的值名。
const (
	envHomeDir        = "TINYPROXYAPI_HOME"
	envAutostartName  = "TINYPROXYAPI_AUTOSTART_NAME"
)

// autostartPlan 描述本实例在开机自启上的参与方式。
type autostartPlan struct {
	// participate 为 false 时，托盘菜单项置灰不可点，且完全不碰注册表。
	participate bool
	// valueName 是 Run 键下的值名；participate 为 true 时有效。
	valueName string
	// reason 说明为什么不参与，写进日志窗口（菜单项没有悬停提示，灰字无法自解释）。
	reason string
}

// resolveAutostartPlan 按 spec §5.7 的表算出本实例的参与方式。
//
//	HOME 未设 + NAME 未设 → 参与，值名 TinyProxyAPI
//	HOME 未设 + NAME 已设 → 参与，值名 = NAME
//	HOME 已设 + NAME 未设 → 不参与（置灰），完全不碰注册表
//	HOME 已设 + NAME 已设 → 参与，值名 = NAME
func resolveAutostartPlan(home, name string) autostartPlan {
	name = strings.TrimSpace(name)
	if name != "" {
		return autostartPlan{participate: true, valueName: name}
	}
	if strings.TrimSpace(home) != "" {
		return autostartPlan{
			participate: false,
			valueName:   "",
			reason:      "本实例设置了 " + envHomeDir + "，不参与开机自启",
		}
	}
	return autostartPlan{participate: true, valueName: autostart.DefaultValueName}
}
```

- [ ] **Step 4: 运行测试，确认通过**

Run: `go test . -run TestResolveAutostartPlan -v`
Expected: PASS（4 个子用例全绿）。

- [ ] **Step 5: 写失败测试 —— 开关切换的失败回滚**

追加到 `main_autostart_test.go`：

```go
// fakeAutostart 是可替换的注册表后端。
type fakeAutostart struct {
	cur      string
	setCalls []string
	setErr   error
	repaired autostart.RepairStatus
	repErr   error
}

func (f *fakeAutostart) Current() (string, error) { return f.cur, nil }
func (f *fakeAutostart) Set(cmd string) error {
	if f.setErr != nil {
		return f.setErr
	}
	f.setCalls = append(f.setCalls, cmd)
	if cmd == "" {
		f.cur = ""
	} else {
		f.cur = cmd
	}
	return nil
}
func (f *fakeAutostart) Repair(cmd string) (autostart.RepairStatus, error) {
	return f.repaired, f.repErr
}

// TestSetAutostart_WritesCommandWhenEnabling 开启时写入完整命令行。
func TestSetAutostart_WritesCommandWhenEnabling(t *testing.T) {
	f := &fakeAutostart{}
	got, err := setAutostart(f, true, `"D:\App\TinyProxyAPI.exe"`, false)
	if err != nil {
		t.Fatalf("setAutostart 失败: %v", err)
	}
	if !got {
		t.Error("开启后状态应为 true")
	}
	if len(f.setCalls) != 1 || f.setCalls[0] != `"D:\App\TinyProxyAPI.exe"` {
		t.Errorf("应写入一次命令行，实际 %v", f.setCalls)
	}
}

// TestSetAutostart_DisablesByEmptyCommand 关闭时写入空串（表示删除）。
func TestSetAutostart_DisablesByEmptyCommand(t *testing.T) {
	f := &fakeAutostart{cur: `"D:\App\TinyProxyAPI.exe"`}
	got, err := setAutostart(f, false, `"D:\App\TinyProxyAPI.exe"`, true)
	if err != nil {
		t.Fatalf("setAutostart 失败: %v", err)
	}
	if got {
		t.Error("关闭后状态应为 false")
	}
	if len(f.setCalls) != 1 || f.setCalls[0] != "" {
		t.Errorf("关闭应写入空串，实际 %v", f.setCalls)
	}
}

// TestSetAutostart_RollsBackOnFailure 写失败时返回旧状态，调用方据此回滚勾选框。
func TestSetAutostart_RollsBackOnFailure(t *testing.T) {
	f := &fakeAutostart{cur: `"D:\old\TinyProxyAPI.exe"`, setErr: errors.New("boom")}
	got, err := setAutostart(f, false, `"D:\App\TinyProxyAPI.exe"`, true)
	if err == nil {
		t.Fatal("写失败应返回错误")
	}
	if !got {
		t.Error("写失败时应返回旧状态 true，供调用方回滚勾选框")
	}
}

// TestSetAutostart_RefusesEmptyCommandWhenEnabling 开启时命令行为空必须拒绝：
// 空串在 Set 里意味着「删除」，误用会把用户已有的自启项删掉。
func TestSetAutostart_RefusesEmptyCommandWhenEnabling(t *testing.T) {
	f := &fakeAutostart{cur: `"D:\old\TinyProxyAPI.exe"`}
	got, err := setAutostart(f, true, "", true)
	if err == nil {
		t.Fatal("空命令行时开启应被拒绝")
	}
	if !got {
		t.Error("被拒绝时应返回旧状态 true")
	}
	if len(f.setCalls) != 0 {
		t.Errorf("被拒绝时不得写注册表，实际 %v", f.setCalls)
	}
}
```

补 import：`errors`、`github.com/gjj2828/TinyProxyAPI/autostart`。

- [ ] **Step 6: 运行测试，确认失败**

Run: `go test . -run TestSetAutostart -v`
Expected: FAIL —— `undefined: setAutostart`。

- [ ] **Step 7: 实现后端接口与 `setAutostart`**

追加到 `main_autostart.go`（记得在 import 块补上 `errors`）：

```go
// autostartStore 是开机自启注册表操作的后端接口。
//
// 抽成接口是为了可测：真实后端会写用户真实的 Run 键，单测不能碰它。
type autostartStore interface {
	// Current 返回当前值；未启用时返回空串。
	Current() (string, error)
	// Set 写入命令行；cmd 为空串表示删除该值。
	Set(cmd string) error
	// Repair 做一次自愈校正，返回三态结果。
	Repair(cmd string) (autostart.RepairStatus, error)
}

// registryAutostart 是真实后端，委托给 autostart 包。
type registryAutostart struct{}

func (registryAutostart) Current() (string, error) { return autostart.Current() }
func (registryAutostart) Set(cmd string) error     { return autostart.Set(cmd) }
func (registryAutostart) Repair(cmd string) (autostart.RepairStatus, error) {
	return autostart.Repair(cmd)
}

// setAutostart 写入/删除注册表值，返回写入后的实际状态。
//
// 写失败时返回 prev（写失败就是没改成）并带上错误：调用方据此把菜单
// 勾选框回滚到实际状态，不留「勾着但没生效」的错觉。
func setAutostart(store autostartStore, want bool, cmd string, prev bool) (bool, error) {
	if want && cmd == "" {
		// 空命令行在 Set 里意味着「删除」：开启时必须挡住，
		// 否则会把用户已有的自启项删掉。
		return prev, errors.New("开机自启命令行为空，无法开启")
	}
	payload := cmd
	if !want {
		payload = ""
	}
	if err := store.Set(payload); err != nil {
		return prev, err
	}
	return want, nil
}
```

- [ ] **Step 8: 运行测试，确认通过**

Run: `go test . -run TestSetAutostart -v`
Expected: PASS。

- [ ] **Step 9: 写失败测试 —— 启动时的初值与自愈**

追加到 `main_autostart_test.go`：

```go
// TestInitAutostart_EnabledWhenValueExists 注册表里有值时勾选框为已勾选。
func TestInitAutostart_EnabledWhenValueExists(t *testing.T) {
	f := &fakeAutostart{cur: `"D:\App\TinyProxyAPI.exe"`}
	enabled, err := initAutostart(f, `"D:\App\TinyProxyAPI.exe"`)
	if err != nil {
		t.Fatalf("initAutostart 失败: %v", err)
	}
	if !enabled {
		t.Error("注册表里有值时初值应为已勾选")
	}
}

// TestInitAutostart_DisabledWhenValueMissing 注册表里没值时为未勾选。
func TestInitAutostart_DisabledWhenValueMissing(t *testing.T) {
	f := &fakeAutostart{}
	enabled, err := initAutostart(f, `"D:\App\TinyProxyAPI.exe"`)
	if err != nil {
		t.Fatalf("initAutostart 失败: %v", err)
	}
	if enabled {
		t.Error("注册表里没值时初值应为未勾选")
	}
}
```

- [ ] **Step 10: 运行测试，确认失败**

Run: `go test . -run TestInitAutostart -v`
Expected: FAIL —— `undefined: initAutostart`。

- [ ] **Step 11: 实现 `initAutostart`**

追加到 `main_autostart.go`：

```go
// initAutostart 启动时读取注册表状态并做一次自愈校正，返回菜单勾选框的初值。
//
// 自愈只在本实例自己的值名上做（autostart 包的值名已被 SetValueName 设好）。
// 读失败时返回 false 与错误：调用方按未勾选显示并记一行 warn，程序照常运行。
func initAutostart(store autostartStore, cmd string) (bool, error) {
	cur, err := store.Current()
	if err != nil {
		return false, err
	}
	enabled := cur != ""

	// 自愈：只有旧目标 exe 不存在时才改写（见 autostart.Repair）。
	status, repErr := store.Repair(cmd)
	switch {
	case repErr != nil:
		// 自愈失败不阻断启动：只记一行 warn，下次启动再试。
		return enabled, repErr
	case status == autostart.RepairRepaired:
		log.Printf("开机自启路径已失效，已自动更新为当前路径")
	case status == autostart.RepairKept:
		log.Printf("注册表里的开机自启指向另一个仍然存在的可执行文件，未改动")
	}
	return enabled, nil
}
```

- [ ] **Step 12: 运行测试，确认通过**

Run: `go test . -run "TestInitAutostart|TestSetAutostart|TestResolveAutostartPlan" -v`
Expected: PASS。

- [ ] **Step 13: Commit**

```bash
git add main_autostart.go main_autostart_test.go
git commit -m "feat: resolve autostart participation rules and wire registry backend"
```

---

### Task 4: 托盘菜单 —— 「开机自启动」菜单项

**Files:**
- Modify: `tray/tray.go`（`Handlers` 加两个字段、菜单加一项、`Tray` 加状态字段与方法）
- Create: `tray/tray_autostart_test.go`

**Interfaces:**
- Consumes: 无（tray 包不认识注册表）
- Produces:

```go
// tray.Handlers 新增字段：
//   OnToggleAutostart func(want bool) // want=true 表示用户想开启
//   AutostartDisabled bool             // true → 「开机自启动」置灰不可点

// Tray 新增方法：
func (t *Tray) SyncAutostartState(checked bool)
```

菜单顺序（spec §5.2）：`打开配置文件 / ─── / 显示日志 / 日志启动时显示 / 记录请求到文件 / ─── / 开机自启动 / ─── / 退出`。

- [ ] **Step 1: 写失败测试 —— 菜单项文案、可勾选、置灰**

Create `tray/tray_autostart_test.go`：

```go
package tray

import (
	"testing"

	"github.com/lxn/walk"
)

// TestSyncAutostartStateSetsCheck 断言勾选状态同步。
func TestSyncAutostartStateSetsCheck(t *testing.T) {
	tr := &Tray{actAutostart: walk.NewAction()}
	tr.SyncAutostartState(true)
	if !tr.actAutostart.Checked() {
		t.Error("「开机自启动」勾选状态未同步")
	}
	tr.SyncAutostartState(false)
	if tr.actAutostart.Checked() {
		t.Error("「开机自启动」勾选状态未同步")
	}
}

// TestBuildAutostartAction 断言菜单项文案与可勾选属性。
func TestBuildAutostartAction(t *testing.T) {
	act := buildAutostartAction(&Tray{}, Handlers{})
	if act.Text() != "开机自启动" {
		t.Errorf("菜单文案应为「开机自启动」，实际 %q", act.Text())
	}
	if !act.Checkable() {
		t.Error("菜单项应为可勾选")
	}
	if act.Checked() {
		t.Error("菜单项初始应为未勾选")
	}
}
```

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test ./tray/ -run "TestSyncAutostartState|TestBuildAutostartAction" -v`
Expected: FAIL —— `undefined: buildAutostartAction` / `t.actAutostart` 不存在。

- [ ] **Step 3: 实现托盘改动**

在 `tray/tray.go` 里：

1. `Handlers` 结构体新增字段：

```go
	// OnToggleAutostart 是「开机自启动」菜单项的回调。
	// want 为用户期望的开启状态（true=想开启，false=想关闭）。
	// 托盘包不碰注册表：写什么、写到哪，由调用方决定。
	OnToggleAutostart func(want bool)
	// AutostartDisabled 为 true 时「开机自启动」置灰不可点
	// （隔离实例且未指定自启值名时用）。
	AutostartDisabled bool
```

2. `Tray` 结构体新增字段 `actAutostart *walk.Action` 与 `autostartEnabled bool`：

```go
type Tray struct {
	trayIcon      *walk.NotifyIcon
	app           *walk.Application
	mainWindow    *walk.MainWindow
	actShowLog    *walk.Action
	actStartup    *walk.Action
	actRequestLog *walk.Action
	actAutostart  *walk.Action
	// autostartEnabled 是「开机自启动」的镜像状态。
	// 用它而不是 act.Checked() 判断用户的意图：walk 会自己翻转勾选框，
	// 且勾选框可能因外部改动（任务管理器里被禁用）而与真实状态不符。
	autostartEnabled bool
}
```

3. 新增构造函数：

```go
// buildAutostartAction 创建「开机自启动」菜单项并挂上回调。
//
// 文案必须一字不差：用户按这句话找开关。菜单项可勾选，初始为未勾选
// （初始勾选状态由调用方按注册表的实际状态设定）。
//
// 单独抽出来是为了单测能在不建窗口的情况下断言文案与可勾选属性。
// 回调里读的是托盘内部的镜像状态 t.autostartEnabled，而不是 act.Checked()：
// walk 会自己翻转勾选框，用它会把「关闭」误判成「开启」。
func buildAutostartAction(t *Tray, h Handlers) *walk.Action {
	act := walk.NewAction()
	act.SetText("开机自启动")
	act.SetCheckable(true)
	if h.OnToggleAutostart != nil {
		act.Triggered().Attach(func() {
			h.OnToggleAutostart(!t.autostartEnabled)
		})
	}
	return act
}
```

（无其它变体：只保留上面这一版 `buildAutostartAction`。）

4. `NewTray` 里构造菜单项并在菜单里插到正确位置：

```go
	// 「开机自启动」单独成组：放在日志那组之后、「退出」之前。
	actAutostart := buildAutostartAction(t, h)
	t.actAutostart = actAutostart
	// 隔离实例且未指定自启值名时置灰不可点（spec §5.7）。
	applyAutostartDisabled(actAutostart, h.AutostartDisabled)
```

配套的小函数（单独抽出来是为了让「置灰」这条行为可单测）：

```go
// applyAutostartDisabled 按设置置灰「开机自启动」菜单项。
//
// 置灰而不是隐藏：文案保持「开机自启动」，用户一眼认得出这个开关存在；
// 至于为什么灰掉，写在日志窗口里（walk 菜单项没有悬停提示）。
func applyAutostartDisabled(act *walk.Action, disabled bool) {
	if act == nil || !disabled {
		return
	}
	_ = act.SetEnabled(false)
}
```

菜单 `Add` 顺序改为：`actOpenConfig` → 分隔线 → `actShowLog` → `actStartup` → `actRequestLog` → 分隔线 → `actAutostart` → 分隔线 → `actExit`。

5. 新增同步方法：

```go
// SyncAutostartState 同步「开机自启动」的勾选状态，并更新镜像状态。
//
// 勾选框反映的是「本次启动读到的注册表状态 + 本程序自己切换的结果」：
// walk 没有「菜单即将展开」事件，无法在每次点开菜单时重读注册表。
func (t *Tray) SyncAutostartState(checked bool) {
	if t.actAutostart == nil {
		return
	}
	t.autostartEnabled = checked
	_ = t.actAutostart.SetChecked(checked)
}
```

- [ ] **Step 4: 运行测试，确认通过**

Run: `go test ./tray/ -v`
Expected: PASS（含原有的 `TestSyncMenuStateSetsRequestLogCheck` 等）。

- [ ] **Step 5: 补一条测试 —— 置灰后不可点**

追加到 `tray/tray_autostart_test.go`：

```go
// TestApplyAutostartDisabled 隔离实例时菜单项置灰不可点。
func TestApplyAutostartDisabled(t *testing.T) {
	act := buildAutostartAction(&Tray{}, Handlers{})
	applyAutostartDisabled(act, true)
	if act.Enabled() {
		t.Error("置灰后菜单项应不可点")
	}
}

// TestApplyAutostartDisabled_KeepsEnabledWhenParticipating 参与开机自启的
// 实例不受影响。
func TestApplyAutostartDisabled_KeepsEnabledWhenParticipating(t *testing.T) {
	act := buildAutostartAction(&Tray{}, Handlers{})
	applyAutostartDisabled(act, false)
	if !act.Enabled() {
		t.Error("未置灰时菜单项应可点")
	}
}
```

- [ ] **Step 6: 运行全部托盘测试**

Run: `go test ./tray/ -v`
Expected: PASS。

- [ ] **Step 7: Commit**

```bash
git add tray/tray.go tray/tray_autostart_test.go
git commit -m "feat: add autostart toggle item to the tray menu"
```

---

### Task 5: 端口绑定 —— 可单测的 `listenOrError`

**Files:**
- Create: `main_listen.go`
- Create: `main_listen_test.go`

**Interfaces:**
- Consumes: 无
- Produces:

```go
// listenOrError 在指定地址上监听。端口被占用时返回错误，调用方据此
// 弹框并退出（spec §5.5）。
func listenOrError(addr string) (net.Listener, error)
```

- [ ] **Step 1: 写失败测试**

Create `main_listen_test.go`：

```go
package main

import (
	"net"
	"testing"
)

// TestListenOrError_FailsWhenPortTaken 自己占住一个端口，再监听同一个地址，
// 必须返回错误——这是「端口被占用时明确报错并退出」的基础。
func TestListenOrError_FailsWhenPortTaken(t *testing.T) {
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatalf("占用端口失败: %v", err)
	}
	defer taken.Close()

	if _, err := listenOrError(taken.Addr().String()); err == nil {
		t.Fatal("端口已被占用时 listenOrError 应返回错误")
	}
}

// TestListenOrError_SucceedsOnFreePort 空闲端口应成功监听。
func TestListenOrError_SucceedsOnFreePort(t *testing.T) {
	ln, err := listenOrError("127.0.0.1:0")
	if err != nil {
		t.Fatalf("空闲端口应监听成功: %v", err)
	}
	_ = ln.Close()
}
```

- [ ] **Step 2: 运行测试，确认失败**

Run: `go test . -run TestListenOrError -v`
Expected: FAIL —— `undefined: listenOrError`。

- [ ] **Step 3: 实现 `main_listen.go`**

```go
// main_listen.go
// 监听端口的建立：把「端口被占用」从一行不起眼的日志变成启动期��硬错误。
package main

import (
	"fmt"
	"net"
)

// listenOrError 在 addr 上建立监听。
//
// 单独抽成函数是为了可单测：先自己占住一个端口再调用它，断言返回错误。
// 端口被占用时必须返回错误——旧实现用 http.ListenAndServe，冲突时只在
// 日志里写一行 server error，托盘图标照常出现，看起来在跑其实没监听。
func listenOrError(addr string) (net.Listener, error) {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return nil, fmt.Errorf("监听 %s 失败: %w", addr, err)
	}
	return ln, nil
}
```

- [ ] **Step 4: 运行测试，确认通过**

Run: `go test . -run TestListenOrError -v`
Expected: PASS。

- [ ] **Step 5: Commit**

```bash
git add main_listen.go main_listen_test.go
git commit -m "feat: add listenOrError helper for early port binding"
```

---

### Task 6: 总装 —— `main.go` 接线

**Files:**
- Modify: `main.go`
- Create: `main_registry_guard_test.go`

**Interfaces:**
- Consumes: Task 2 的 `autostart.*`、Task 3 的 `resolveAutostartPlan` / `setAutostart` / `initAutostart` / `registryAutostart`、Task 4 的 `tray.Handlers.OnToggleAutostart` / `AutostartDisabled` / `SyncAutostartState`、Task 5 的 `listenOrError`
- Produces: 完整的用户可见行为（菜单项、开机自启、端口冲突弹框）

- [ ] **Step 1: 在 `main.go` 的 import 块加上 `autostart`**

```go
	"github.com/gjj2828/TinyProxyAPI/autostart"
```

（`net` 不必加：`ln` 由 `listenOrError` 返回，类型靠推断；`net` 只在 `main_listen.go` 里用。）

- [ ] **Step 2: 写失败测试 —— 热重载路径绝不写注册表（Review Focus 3）**

Create `main_registry_guard_test.go`：

```go
package main

import (
	"os"
	"strings"
	"testing"
)

// TestReloadPathNeverWritesRegistry 热重载路径绝不能碰注册表。
//
// 用户在任务管理器「启动」里手工关掉开机自启后，一次无关的配置重载
// 不应该把它悄悄写回来。热重载逻辑在 main.go 的 reload goroutine 里，
// 这里做源码级断言：reload goroutine 所在的代码块里不得出现 autostart.Set
// 或 autostart.Current。
func TestReloadPathNeverWritesRegistry(t *testing.T) {
	src, err := os.ReadFile("main.go")
	if err != nil {
		t.Fatalf("读取 main.go 失败: %v", err)
	}
	text := string(src)
	// 截取热重载 goroutine 所在的代码块：从 "go func() {" 到
	// "for range reload {" 之后的那一段。
	idx := strings.Index(text, "for range reload {")
	if idx < 0 {
		t.Fatal("main.go 里找不到热重载循环")
	}
	block := text[idx:]
	if end := strings.Index(block, "\n\t}\n"); end > 0 {
		block = block[:end]
	}
	for _, forbidden := range []string{"autostart.Set", "autostart.Current", "setAutostart("} {
		if strings.Contains(block, forbidden) {
			t.Errorf("热重载路径不得出现 %s", forbidden)
		}
	}
}
```

- [ ] **Step 3: 运行测试，确认通过**

Run: `go test . -run TestReloadPathNeverWritesRegistry -v`
Expected: PASS（当前 main.go 的重载块里确实没有注册表调用）。这条是**回归护栏**，后续 Step 改 main.go 时要保证它一直绿。

- [ ] **Step 4: 在日志出口装配完成后、创建托盘之前，接入开机自启与端口绑定**

在 `main.go` 中，`log.SetOutput(sink)` 与 `log.SetFlags(log.LstdFlags)` 之后、`tray.NewTray(...)` 之前，插入：

```go
	// 开机自启：先算本实例的参与方式，再读注册表初值并做一次自愈校正。
	//
	// 顺序有意为之：这一段必须早于创建托盘——菜单项的勾选初值与置灰状态
	// 都要在托盘建好前定下来。
	autostartPlan := resolveAutostartPlan(os.Getenv(envHomeDir), os.Getenv(envAutostartName))
	var autostartEnabled bool
	if !autostartPlan.participate {
		// 隔离实例：完全不碰注册表，菜单项置灰。
		log.Printf("info: %s", autostartPlan.reason)
	} else {
		autostart.SetValueName(autostartPlan.valueName)
		exePath, exeErr := os.Executable()
		if exeErr != nil {
			log.Printf("warn: 获取当前程序路径失败，开机自启不可用: %v", exeErr)
		} else {
			autostartCmd = autostart.Command(exePath, configPath)
			enabled, initErr := initAutostart(registryAutostart{}, autostartCmd)
			if initErr != nil {
				log.Printf("warn: 读取开机自启状态失败: %v", initErr)
			}
			autostartEnabled = enabled
		}
	}
```

并在包级 `var (...)` 块里加 `autostartCmd string`（保存本实例应写入的命令行）。

- [ ] **Step 5: 把端口绑定前移**

`main.go` 当前在 `srv := rec.Middleware(h)` 之后有：

```go
	addr := conf.Server.Addr
	go func() {
		log.Printf("server listening on %s", addr)
		if err := http.ListenAndServe(addr, srv); err != nil {
			log.Printf("server error: %v", err)
		}
	}()
```

改为：先取地址、在 Step 4 之前（或同一位置的托盘创建之前）建立监听：

```go
	// 监听地址在启动时确定一次：热重载只改 matcher 与限流上限，不改监听地址。
	addr := conf.Server.Addr
	// 端口冲突必须在创建托盘之前暴露：否则第二个实例会留下托盘图标，
	// 看起来在跑其实没监听（spec §5.5）。
	ln, err := listenOrError(addr)
	if err != nil {
		msg := fmt.Sprintf("端口 %s 已被占用，程序可能已经在运行", addr)
		log.Printf("server error: %s", msg)
		showError("启动失败", msg)
		_ = sink.Close()
		if logWin != nil {
			logWin.Hide()
		}
		os.Exit(1)
	}
```

把这段放在 **Step 4 的代码之前**（即日志出口装配之后、托盘创建之前），并把原来的 `go func(){...}()` 换成：

```go
	go func() {
		log.Printf("server listening on %s", addr)
		if err := http.Serve(ln, srv); err != nil {
			log.Printf("server error: %v", err)
		}
	}()
```

注意：`ln` 必须在 `srv` 创建之前就拿到，但 `http.Serve(ln, srv)` 仍放在 `srv` 之后——监听套接字先建立，连接进 backlog 队列，等 handler 就绪后自然被服务。

- [ ] **Step 6: 托盘接线**

在 `tray.NewTray(app, tray.Handlers{...})` 的字面量里加两个字段：

```go
		// 「开机自启动」：勾选即写注册表，取消勾选即删注册表值。
		// 写失败只降级告警（warn 一行），勾选框回滚到实际状态。
		OnToggleAutostart: func(want bool) {
			// 不参与的实例直接忽略（菜单项本就是灰的，这里是第二道保险）。
			// autostartCmd 为空说明取不到 exe 路径：此时若继续写，空串会被
			// 当成「删除」——那会把用户已有的自启项删掉，必须挡住。
			if !autostartPlan.participate || autostartCmd == "" {
				return
			}
			enabled, toggleErr := setAutostart(registryAutostart{}, want, autostartCmd, autostartEnabled)
			if toggleErr != nil {
				log.Printf("warn: 开机自启动切换失败: %v", toggleErr)
			}
			autostartEnabled = enabled
			tr.SyncAutostartState(enabled)
		},
		// 隔离实例（设了 TINYPROXYAPI_HOME 且没指定自启值名）不参与开机自启：
		// 菜单项置灰不可点。
		AutostartDisabled: !autostartPlan.participate,
```

- [ ] **Step 7: 同步菜单勾选初值**

在 `tr.SetTooltip("TinyProxyAPI")` 之后加一行：

```go
	// 「开机自启动」的勾选初值 = 注册表里的实际状态。
	tr.SyncAutostartState(autostartEnabled)
```

- [ ] **Step 8: 编译并跑全部测试**

Run: `go build ./... && go test ./... -v`
Expected: 全部 PASS，无编译错误。若 `go vet` 有告警，一并修掉。

- [ ] **Step 9: Commit**

```bash
git add main.go main_registry_guard_test.go
git commit -m "feat: wire autostart toggle and early port binding into main"
```

---

### Task 7: 文档同步 —— README 中英文两版

**Files:**
- Modify: `README.md`
- Modify: `README_EN.md`

**Interfaces:**
- Consumes: Task 6 的最终行为
- Produces: 无代码接口

- [ ] **Step 1: 改 `README.md` 的托盘菜单表**

在 `## 系统托盘（Windows）` 的菜单表格里，`| 记录请求到文件 | ... |` 之后、`| 打开配置文件 | ... |` 之前插入一行：

```markdown
| 开机自启动 | 勾选后下次开机登录自动运行（状态存于 Windows 注册表，默认关闭） |
```

- [ ] **Step 2: 在 `README.md` 的「### 界面状态」小节之后新增「### 开机自启动」小节**

```markdown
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
程序会弹窗提示「端口 :3178 已被占用，程序可能已经在运行」并退出，**不会**留下
托盘图标——避免出现「图标在、其实没在监听」的假运行状态。
```

- [ ] **Step 3: 改 `README_EN.md` 的对应内容**

英文版同步补三处：托盘菜单表新增一行 `| 开机自启动 | Check to start automatically after Windows sign-in (state lives in the Windows registry, off by default) |`；新增 `### Start on boot` 小节（逐段对应上面的中文小节，`HKEY_CURRENT_USER\Software\Microsoft\Windows\CurrentVersion\Run`、值名 `TinyProxyAPI`、quoted absolute exe path、`--config`、self-heal、不改写仍存在的旧目标）；新增 `### Port already in use` 小节（弹窗并退出、不留托盘图标）。

- [ ] **Step 4: 检查两版都提到「开机自启动」与端口冲突**

```bash
Select-String -Path README.md -Pattern "开机自启动","端口被占用"
Select-String -Path README_EN.md -Pattern "Start on boot","Port already in use"
```

Expected: 两个文件都能匹配到各自的两处。

- [ ] **Step 5: Commit**

```bash
git add README.md README_EN.md
git commit -m "docs: document autostart switch and port conflict behavior"
```

---

### Task 8: 人工验收（worktree，端口 :3179）

**Files:**
- 无（只跑程序、查注册表）

**Interfaces:**
- Consumes: Task 6 的产物
- Produces: spec §8 八条验收要点的实测结论

- [ ] **Step 1: 构建 worktree 产物**

在 `D:\Documents\Projects\TinyProxyAPI\.worktrees\autostart` 下走 `build.cmd`
（`icacls` 那步要在**普通 PowerShell**里跑，DSH 工具通道里会报 Access is denied——
脚本已自带检测与警告，不要把那行警告当噪音删掉）。

- [ ] **Step 2: 准备隔离配置**

把主工作区的 `config.toml` 拷到 worktree 根目录，只把 `[server]` 的 `addr` 改成 `:3179`，用显式 UTF-8 读写：

```powershell
$src = "D:\Documents\Projects\TinyProxyAPI\config.toml"
$dst = "D:\Documents\Projects\TinyProxyAPI\.worktrees\autostart\config.toml"
$t = [IO.File]::ReadAllText($src, [Text.Encoding]::UTF8).Replace('addr = ":3178"', 'addr = ":3179"')
[IO.File]::WriteAllText($dst, $t, (New-Object Text.UTF8Encoding($false)))
```

- [ ] **Step 3: 验收 7 —— 隔离实例默认不参与开机自启**

```powershell
$env:TINYPROXYAPI_HOME = "$env:TEMP\tinyproxyapi\autostart"
Start-Process "D:\Documents\Projects\TinyProxyAPI\.worktrees\autostart\TinyProxyAPI.exe"
```

打开托盘菜单：**「开机自启动」应为灰色不可点**；日志窗口里应出现一行说明
「本实例设置了 TINYPROXYAPI_HOME，不参与开机自启」。

```powershell
reg query "HKCU\Software\Microsoft\Windows\CurrentVersion\Run" /v TinyProxyAPI
```

Expected: 该值**不存在**（或保持原样，未被本实例改动）。

- [ ] **Step 4: 验收 8 —— 指定自启值名后可参与，且不碰主实例的值**

```powershell
# 先停掉上一个隔离实例，再带自启值名启动
$env:TINYPROXYAPI_AUTOSTART_NAME = "TinyProxyAPI-dev"
Start-Process "D:\Documents\Projects\TinyProxyAPI\.worktrees\autostart\TinyProxyAPI.exe"
```

托盘里「开机自启动」应可点。勾选后：

```powershell
reg query "HKCU\Software\Microsoft\Windows\CurrentVersion\Run" /v TinyProxyAPI-dev
reg query "HKCU\Software\Microsoft\Windows\CurrentVersion\Run" /v TinyProxyAPI
```

Expected: `TinyProxyAPI-dev` 有值（内容是带引号的 worktree exe 路径，且因为 config.toml 在 exe 旁边**不带** `--config`）；`TinyProxyAPI` 不受本实例影响。验完删除：

```powershell
reg delete "HKCU\Software\Microsoft\Windows\CurrentVersion\Run" /v TinyProxyAPI-dev /f
```

- [ ] **Step 5: 验收 4 —— 端口占用弹框并退出**

保持主实例（`:3178`）在跑，再启动一个指向 `:3178` 的实例（或临时把 worktree 配置的 `addr` 改成 `:3178` 启动一次）。

Expected: 立刻弹出「启动失败 / 端口 :3178 已被占用，程序可能已经在运行」，
进程退出，**没有第二个托盘图标**；日志文件里有同一条信息。

- [ ] **Step 6: 验收 3 —— 自愈**

手工把注册表里的值改成一个不存在的路径：

```powershell
reg add "HKCU\Software\Microsoft\Windows\CurrentVersion\Run" /v TinyProxyAPI-dev /t REG_SZ /d "\"D:\nonexistent\TinyProxyAPI.exe\"" /f
```

重启隔离实例。Expected: 日志出现「开机自启路径已失效，已自动更新为当前路径」，
注册表值恢复为当前 exe 路径。

再把值改成一个**仍然存在**的 exe 路径（例如 `C:\Windows\System32\notepad.exe`），
重启隔离实例。Expected: 值**保持不变**，日志出现「注册表里的开机自启指向另一个仍然存在的可执行文件，未改动」。

- [ ] **Step 7: 验收 1/2 —— 主实例的开关**

用**未设** `TINYPROXYAPI_HOME` / `TINYPROXYAPI_AUTOSTART_NAME` 的环境启动一次
（用一个独立目录放 exe + config.toml，避免动主工作区）：

Expected: 菜单出现「开机自启动」，默认未勾选；勾选后

```powershell
reg query "HKCU\Software\Microsoft\Windows\CurrentVersion\Run" /v TinyProxyAPI
```

能看到带引号的 exe 路径；取消勾选后该值消失。

- [ ] **Step 8: 清理环境变量**

```powershell
Remove-Item Env:TINYPROXYAPI_HOME -ErrorAction SilentlyContinue
Remove-Item Env:TINYPROXYAPI_AUTOSTART_NAME -ErrorAction SilentlyContinue
```

并确认主实例（`:3178`）仍在正常运行、未被本次验收打断。

- [ ] **Step 9: 验收结论记进 commit（或单独提交一份验收记录）**

若发现与 spec 不符的行为，**先修代码再改 spec**，不要改 spec 去迁就实现。

```bash
git status
git log --oneline -8
```

---

## 计划自检

- **Spec 覆盖**：§5.1 Run 键机制 → Task 2（`Command`、`Set`）；§5.2 托盘菜单 → Task 4 + Task 6 Step 6/7；§5.3 状态权威 → Task 6 Step 2（重载不写注册表）+ Task 3（注册表为唯一真相）；§5.4 失败处理 → Task 3 Step 5（回滚）、Task 6 Step 4/6（warn）；§5.5 端口占用 → Task 5 + Task 6 Step 5 + Task 8 Step 5；§5.6 自愈 → Task 2 Step 9/11 + Task 3 Step 9/11 + Task 8 Step 6；§5.7 多实例隔离 → Task 3 Step 1/3 + Task 4（置灰）+ Task 8 Step 3/4；§6 差异说明 → 无代码；§7 实现者须知 → Task 2/3 的接口定义；§8 验收要点 → Task 8 全部八条；README 同步 → Task 7。
- **类型一致**：`autostart.RepairStatus` 三态常量名在 Task 2 定义、Task 3 引用，一致；`setAutostart(store, want, cmd, prev)` 的签名在 Task 3 定义、Task 6 调用，一致；`tray.SyncAutostartState(bool)` 在 Task 4 定义、Task 6 调用，一致；`listenOrError(addr string)` 在 Task 5 定义、Task 6 调用，一致。
- **比例**：计划共 8 个 Task，每 Task 4–9 步；代码块只给「接口签名 + 关键实现 + 测试断言」，算法主体留给实现者。
