# 上游模型名改写（模型别名）实现计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use superpowers:subagent-driven-development (recommended) or superpowers:executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 让平台可以声明「客户端可见模型名 → 上游真实模型名」的别名表，转发前把请求体顶层 `model` 字段改写成上游真名。

**Architecture:** 三层改动。`config` 给 `Platform` 加 `ModelAliases map[string]string` 字段并校验；新增 `modelalias` 包负责字节保留的 JSON 顶层 `model` 值替换（用 `json.Decoder.InputOffset()` 定位偏移后拼接，不重新序列化）；`handler` 在平台解析之后、转发之前查别名并调用改写，同时同步 `ContentLength` / `Content-Length` / `TransferEncoding`。

**Tech Stack:** Go 1.26.5、`github.com/pelletier/go-toml/v2` v2.4.3、标准库 `encoding/json`、标准库 `testing`。

**设计依据：** `docs/superpowers/specs/2026-12-08-model-alias-design.md`

## Global Constraints

- **工作目录**：全部开发在 worktree `<repo>/.worktrees/model-alias` 内进行，不动主工作区。创建方式见 Task 0。
- **注释与文档语言**：中文（跟随项目既有约定，参见 `AGENTS.md`）。
- **Commit message**：Conventional Commits 英文正文，前缀用 `feat` / `fix` / `docs` / `test` / `chore`（跟随仓库既有历史）。
- **Go 版本**：`go 1.26.5`，不新增任何依赖。
- **端口**（仅 Task 5 验收用）：`:3178` 归在用的主实例，验收实例用 `:3179`；启动前 `netstat -ano | findstr :3179` 确认未占用。
- **验收实例隔离**：验收时设置 `TINYPROXYAPI_HOME` 到 `%TEMP%\tinyproxyapi\model-alias`，不污染主实例的 state 与日志。
- **验收配置**：从主工作区 `config.toml` 拷贝到 worktree 根目录，**只改 `[server]` 的 `addr`**。改端口必须用显式 UTF-8 读写（见 Task 5 Step 3），不能用 `Get-Content | Set-Content` 管道——默认编码会把中文注释写成无效 UTF-8，程序启动即弹「配置加载失败」。
- **构建入口**：worktree 内走 `build.cmd`（`build.ps1` 结尾的 `icacls` 那步是功能性代码，不能删）。
- **不中断在用实例**：不得停止或重启主工作区的 `:3178` 进程，不改主工作区的 `config.toml`。
- **不新增顶层配置 key**：`model_aliases` 挂在 `[platforms]` 段内部，不受「顶层 key 必须放在所有 `[table]` 之前」的限制。

---

### Task 0: 创建 worktree

**Files:**
- 无代码改动（只创建目录与分支）

**Interfaces:**
- Consumes: 无
- Produces: worktree 目录 `D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias`，分支名 `feature/model-alias`

- [ ] **Step 1: 确认 worktree 目录未被占用**

```powershell
cd D:\Documents\Projects\TinyProxyAPI
git worktree list
Test-Path .worktrees\model-alias
```

Expected: `git worktree list` 只列出主工作区；`Test-Path` 输出 `False`。

- [ ] **Step 2: 创建 worktree 与分支**

```powershell
cd D:\Documents\Projects\TinyProxyAPI
git worktree add .worktrees\model-alias -b feature/model-alias
```

Expected: 输出 `Preparing worktree ...` 与 `HEAD is now at ...`。`.worktrees/` 已被 `.gitignore` 忽略，`git status` 不应出现该目录。

- [ ] **Step 3: 确认基线测试全绿**

```powershell
cd D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias
go test ./...
```

Expected: 所有包 `ok`，无 FAIL。这一步确认基线干净——后续任务失败时能确定是自己引入的。

- [ ] **Step 4: 后续任务的工作目录**

以下所有任务的命令都在 `D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias` 下执行。

---

### Task 1: config 平台别名字段与校验

**Files:**
- Modify: `config/loader.go`（`Platform` 结构体 + `LoadConfig` 校验段）
- Test: `config/loader_test.go`

**Interfaces:**
- Consumes: 无
- Produces:
  - `config.Platform.ModelAliases map[string]string`（TOML key `model_aliases`）
  - `config.LoadConfig` 在别名键或值为空字符串时返回错误，错误文本含 `[platforms].<平台ID>.model_aliases`

**背景：** 别名放在平台段内部，避开 `config/loader.go:158-171` 把 `[models]` 下任何 map 值当作「协议子表」的既有判定。`[models]` 的解析逻辑本任务完全不动。

- [ ] **Step 1: 写失败的测试**

在 `config/loader_test.go` 末尾追加：

```go
// TestLoadConfig_PlatformModelAliases 验证平台的 model_aliases 被正确解析，
// 且两种 TOML 写法（子表风格、单行 inline）都支持。
func TestLoadConfig_PlatformModelAliases(t *testing.T) {
	cases := []struct {
		name    string
		content string
	}{
		{
			name: "table-style",
			content: `
[platforms.intern-ai]
base_url = "https://discovery-api.intern-ai.org.cn"
api_key = "sk-intern"
rpm = 3

[platforms.intern-ai.model_aliases]
"deepseek-flash" = "deepseek-v4.1-flash-1017"
`,
		},
		{
			name: "inline-style",
			content: `
[platforms]
"intern-ai" = { base_url = "https://discovery-api.intern-ai.org.cn", api_key = "sk-intern", rpm = 3, model_aliases = { "deepseek-flash" = "deepseek-v4.1-flash-1017" } }
`,
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpfile, err := os.CreateTemp("", "config-*.toml")
			if err != nil {
				t.Fatalf("create temp file: %v", err)
			}
			defer os.Remove(tmpfile.Name())
			if _, err := tmpfile.WriteString(tc.content); err != nil {
				t.Fatalf("write temp file: %v", err)
			}
			tmpfile.Close()

			cfg, err := LoadConfig(tmpfile.Name())
			if err != nil {
				t.Fatalf("LoadConfig failed: %v", err)
			}
			p, ok := cfg.Platforms["intern-ai"]
			if !ok {
				t.Fatalf("expected platform intern-ai, got %v", cfg.Platforms)
			}
			if p.ModelAliases["deepseek-flash"] != "deepseek-v4.1-flash-1017" {
				t.Errorf("expected alias deepseek-flash -> deepseek-v4.1-flash-1017, got %q", p.ModelAliases["deepseek-flash"])
			}
			if p.RPM != 3 {
				t.Errorf("expected rpm 3, got %d", p.RPM)
			}
		})
	}
}

// TestLoadConfig_EmptyModelAliasFails 验证别名键或值为空字符串时报错，
// 错误文本含平台 ID 与 model_aliases 段名。
func TestLoadConfig_EmptyModelAliasFails(t *testing.T) {
	cases := []struct {
		name      string
		content   string
		wantInErr string
	}{
		{
			name: "empty-key",
			content: `
[platforms.intern-ai]
base_url = "https://x"
api_key = "k"

[platforms.intern-ai.model_aliases]
"" = "deepseek-v4.1-flash-1017"
`,
			wantInErr: "[platforms].intern-ai.model_aliases",
		},
		{
			name: "empty-value",
			content: `
[platforms.intern-ai]
base_url = "https://x"
api_key = "k"

[platforms.intern-ai.model_aliases]
"deepseek-flash" = ""
`,
			wantInErr: "[platforms].intern-ai.model_aliases",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpfile, err := os.CreateTemp("", "config-*.toml")
			if err != nil {
				t.Fatalf("create temp file: %v", err)
			}
			defer os.Remove(tmpfile.Name())
			if _, err := tmpfile.WriteString(tc.content); err != nil {
				t.Fatalf("write temp file: %v", err)
			}
			tmpfile.Close()

			_, err = LoadConfig(tmpfile.Name())
			if err == nil {
				t.Fatal("expected LoadConfig to fail on empty model alias")
			}
			if !strings.Contains(err.Error(), tc.wantInErr) {
				t.Errorf("expected error to contain %q, got %v", tc.wantInErr, err)
			}
		})
	}
}
```

如果 `config/loader_test.go` 顶部还没 import `strings`，补上：

```go
import (
	"os"
	"slices"
	"strings"
	"testing"
)
```

- [ ] **Step 2: 运行测试确认失败**

```powershell
cd D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias
go test ./config/ -run "TestLoadConfig_PlatformModelAliases|TestLoadConfig_EmptyModelAliasFails" -v
```

Expected: 编译失败，报 `p.ModelAliases undefined`（`config.Platform` 还没有该字段）。

- [ ] **Step 3: 加字段**

在 `config/loader.go` 的 `Platform` 结构体里，`ID` 字段之前插入：

```go
	// ModelAliases 是该平台的上游模型名别名表：
	// 键 = 客户端可见的模型名，值 = 上游真实模型名。
	// 缺省为空表示不改写——请求体的 model 原样转发给上游。
	ModelAliases map[string]string `toml:"model_aliases"`
```

改完的结构体：

```go
type Platform struct {
	BaseURL string `toml:"base_url"`
	APIKey  string `toml:"api_key"`
	// RPM 是该平台每分钟允许的请求数（严格滚动 60 秒窗口）。
	// 0 或缺省表示不限流；负数是配置错误。
	RPM int `toml:"rpm"`
	// ModelAliases 是该平台的上游模型名别名表：
	// 键 = 客户端可见的模型名，值 = 上游真实模型名。
	// 缺省为空表示不改写——请求体的 model 原样转发给上游。
	ModelAliases map[string]string `toml:"model_aliases"`
	// ID 是该平台在 [platforms] 中的 key，由 matcher 填充。
	// 带 toml:"-" 以免 go-toml 把平台表里的 id key 当成配置解析。
	ID string `toml:"-"`
}
```

- [ ] **Step 4: 加校验**

在 `config/loader.go` 的 `LoadConfig` 里，紧跟现有的 rpm 负数校验循环之后插入：

```go
	// 别名键与别名值都不得为空：空别名意味着「静默不改写」或「把模型名改成空」，
	// 两者都是配置写错而非可接受的语义，必须显式报错。
	for id, p := range cfg.Platforms {
		for alias, upstream := range p.ModelAliases {
			if alias == "" {
				return nil, fmt.Errorf("config: [platforms].%s.model_aliases must not contain an empty alias key", id)
			}
			if upstream == "" {
				return nil, fmt.Errorf("config: [platforms].%s.model_aliases.%s must not be empty", id, alias)
			}
		}
	}
```

（可以合并进现有的 rpm 校验循环，但保持独立循环更易读。）

- [ ] **Step 5: 运行测试确认通过**

```powershell
cd D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias
go test ./config/ -v
```

Expected: 新增两个测试 PASS，原有 config 测试全部 PASS。

- [ ] **Step 6: 提交**

```powershell
cd D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias
git add config/loader.go config/loader_test.go
git commit -m "feat(config): add per-platform model alias table"
```

---

### Task 2: modelalias 包

**Files:**
- Create: `modelalias/modelalias.go`
- Create: `modelalias/modelalias_test.go`

**Interfaces:**
- Consumes: 无
- Produces: `modelalias.SetModel(body []byte, model string) []byte` —— 返回把 body 顶层 `model` 字段值替换为 `model` 后的字节。body 不是 JSON 对象、没有顶层 `model`、顶层 `model` 不是字符串、或遇到任何异常情况时，**原样返回 body**（不改写、不 panic）。顶层出现重复 `model` 键时只替换**最后一个**（与 `json.Unmarshal` 取值一致——见下方「实现约束」的补充说明）。

**实现约束（已实测验证，务必遵守）：**

- **不要用「收集字段再重新序列化」的做法**。实测那种做法会丢掉缩进与换行：122 字节的 pretty body 重建后变 105 字节，「其余字段原样保留」的承诺不成立。
- 用 `json.Decoder` 逐 token 扫顶层对象，对每个成员用 `json.RawMessage` 取到值的**原始字节**，再用 `dec.InputOffset()` 定位该值在 body 中的字节区间（`start = end - len(raw)`），**只替换该区间**，其余字节一个不动。
- `dec.InputOffset()` 返回 `int64`，与 `len(raw)` 相减要显式转 `int`。

> **实施期补充（Task 3 评审后修订）**：本计划原稿写的是「重复 `model` 键只替换第一个」，
> 实现后被推翻，改为**替换最后一个**。原因：调用方解析 `model` 名用的是 `json.Unmarshal`，
> 它在重复键时保留最后一个。若改写第一个，别名查找命中最后一个的值、被改写的却是
> 第一个的值，上游仍看到旧名——改写等于不生效。
> 终审时进一步把目标键的选取规则补齐到与 `json.Unmarshal` 完全一致：
> 键名大小写不敏感（`Model`/`MODEL` 也算）、`null` 值被忽略（保留此前的值）、
> 顶层对象必须完整闭合（缺右括号/尾逗号等非法 JSON 不改写）。
> 下方代码片段已同步为最终实现。
> 该行为变更已获用户确认（2026-12-08，合并到 master 前）。

- [ ] **Step 1: 写失败的测试**

创建 `modelalias/modelalias_test.go`：

```go
// modelalias/modelalias_test.go
package modelalias

import (
	"bytes"
	"testing"
)

// TestSetModel_ReplacesTopLevelModel 验证顶层 model 被替换，
// 其余字段的字节原样保留（含缩进、换行、含逗号的字符串值）。
func TestSetModel_ReplacesTopLevelModel(t *testing.T) {
	body := []byte("{\n  \"model\": \"deepseek-flash\",\n  \"stream\": true,\n  \"input\": [{\"role\": \"user\", \"content\": \"hi, there\"}],\n  \"note\": \"a, b\"\n}")
	got := SetModel(body, "deepseek-v4.1-flash-1017")

	want := "{\n  \"model\": \"deepseek-v4.1-flash-1017\",\n  \"stream\": true,\n  \"input\": [{\"role\": \"user\", \"content\": \"hi, there\"}],\n  \"note\": \"a, b\"\n}"
	if string(got) != want {
		t.Errorf("expected %q, got %q", want, string(got))
	}
}

// TestSetModel_KeepsUnrelatedBytesUnchanged 验证除 model 值之外，
// body 的每一个字节都与原文一致（用「删掉 model 片段后与原文逐字节比对」的方式钉住）。
func TestSetModel_KeepsUnrelatedBytesUnchanged(t *testing.T) {
	body := []byte("{\n  \"model\" : \"old\" ,\n  \"x\": 1,\n  \"y\": [1, 2, 3]\n}")
	got := SetModel(body, "new")

	// got 去掉被替换的那段新值后，应当与 body 去掉旧值后完全一致
	gotStripped := bytes.Replace(got, []byte(`"new"`), []byte(`"old"`), 1)
	if !bytes.Equal(gotStripped, body) {
		t.Errorf("unrelated bytes changed:\n original: %q\n stripped: %q", string(body), string(gotStripped))
	}
}

// TestSetModel_LeavesNestedModelAlone 验证嵌套结构里的 model 字段不被改动。
func TestSetModel_LeavesNestedModelAlone(t *testing.T) {
	body := []byte(`{"model":"old","tools":[{"model":"nested-old"}]}`)
	got := SetModel(body, "new")

	if !bytes.Contains(got, []byte(`"model":"nested-old"`)) {
		t.Errorf("nested model must stay unchanged, got %q", string(got))
	}
	if !bytes.Contains(got, []byte(`"model":"new"`)) {
		t.Errorf("top-level model must be replaced, got %q", string(got))
	}
}

// TestSetModel_ReplacesLastDuplicate 验证顶层重复 model 键时替换最后一个
// （与 json.Unmarshal 语义一致：它保留重复键中的最后一个）。
func TestSetModel_ReplacesLastDuplicate(t *testing.T) {
	body := []byte(`{"model":"first","model":"second"}`)
	got := SetModel(body, "new")

	want := `{"model":"first","model":"new"}`
	if string(got) != want {
		t.Errorf("expected %q, got %q", want, string(got))
	}
}

// TestSetModel_NoOpCases 验证各种不满足改写条件的输入都原样返回。
func TestSetModel_NoOpCases(t *testing.T) {
	cases := []struct {
		name string
		body string
	}{
		{name: "not-json", body: `not json at all`},
		{name: "empty", body: ``},
		{name: "array", body: `["model","old"]`},
		{name: "no-model-field", body: `{"stream":true}`},
		{name: "model-not-string", body: `{"model":123}`},
		{name: "model-null", body: `{"model":null}`},
		{name: "model-object", body: `{"model":{"id":"old"}}`},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := SetModel([]byte(tc.body), "new")
			if string(got) != tc.body {
				t.Errorf("expected body unchanged %q, got %q", tc.body, string(got))
			}
		})
	}
}

// TestSetModel_EscapesNewValue 验证别名值里的引号被正确转义。
func TestSetModel_EscapesNewValue(t *testing.T) {
	body := []byte(`{"model":"old","x":1}`)
	got := SetModel(body, `we"ird`)

	want := `{"model":"we\"ird","x":1}`
	if string(got) != want {
		t.Errorf("expected %q, got %q", want, string(got))
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

```powershell
cd D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias
go test ./modelalias/ -v
```

Expected: 编译失败，报 `undefined: SetModel`（包还不存在）。

- [ ] **Step 3: 写实现**

创建 `modelalias/modelalias.go`：

```go
// Package modelalias 负责把请求体顶层 model 字段改写成上游真实模型名。
//
// 平台可以声明「客户端可见模型名 → 上游真实模型名」的别名表：
// 客户端（例如 Codex CLI）只认稳定的名字，同一个名字打到不同上游时，
// 各上游的真实模型名可能不同，由平台的别名表在转发前改写。
//
// 本包只做一件事：把 body 顶层 model 字段的值换掉。
// 改写采用**偏移拼接**而非重新序列化——重新序列化会丢掉缩进与换行，
// 其余字段不再「原样保留」；偏移拼接只动 model 值的字节区间，
// body 的其余字节一个不动。
package modelalias

import (
	"bytes"
	"encoding/json"
)

// SetModel 返回把 body 顶层 model 字段的值替换为 model 后的字节。
//
// 目标键的选取规则与 json.Unmarshal 解到 `struct{ Model string }` 时完全一致，
// 以保证「别名查找用的值」与「被改写的键」永远是同一个：
//   - 键名先精确匹配 "model"，匹配不到再按大小写不敏感匹配（"Model"、"MODEL" 同理）；
//   - 重复键时**最后一个**生效；
//   - 值为 null 时被忽略（保留此前的值），与 json.Unmarshal 一致；
//   - 值为数字/布尔/对象/数组时 json.Unmarshal 会报类型错误，整个请求非法，不改写。
//
// 以下情况原样返回 body（不改写、不报错）：
//   - body 的顶层不是一个合法的 JSON 对象（非法 JSON、数组、标量等）；
//   - body 没有顶层 model 字段；
//   - 顶层 model 的值不是字符串。
//
// 注意：本包只扫顶层对象，不校验 body 尾部是否有多余内容——尾部有多余字节时
// 仍会改写顶层 model（body 本身是否合法由上游判定）。
//
// 返回值可能是 body 本身（未改写时），调用方不应假设一定是新切片。
func SetModel(body []byte, model string) []byte {
	start, end, ok := findModelValue(body)
	if !ok {
		return body
	}
	encoded, err := json.Marshal(model)
	if err != nil {
		// json.Marshal 对字符串几乎不会失败；真失败就保持原样，不改写。
		return body
	}
	var out bytes.Buffer
	out.Grow(len(body) - (end - start) + len(encoded))
	out.Write(body[:start])
	out.Write(encoded)
	out.Write(body[end:])
	return out.Bytes()
}

// findModelValue 定位 body 顶层 model 字段的**值**在 body 中的字节区间 [start, end)。
// 找到返回 (start, end, true)；找不到或 body 结构不符返回 (0, 0, false)。
//
// 实现要点：
//   - 用 json.Decoder 逐 token 扫顶层对象的每个成员；
//   - 每个成员的值用 json.RawMessage 接收，拿到的是**原始字节**（含引号等转义）；
//   - 解码完该值后 dec.InputOffset() 指向值末尾，减去 raw 的长度即值起点；
//   - 键名按 json.Unmarshal 的规则匹配（大小写不敏感），重复键取**最后一个**
//     生效的值，与调用方解析 model 名的语义完全一致。
func findModelValue(body []byte) (int, int, bool) {
	dec := json.NewDecoder(bytes.NewReader(body))

	tok, err := dec.Token()
	if err != nil {
		return 0, 0, false
	}
	delim, ok := tok.(json.Delim)
	if !ok || delim != '{' {
		// 顶层不是对象：没有「顶层 model 字段」可言。
		return 0, 0, false
	}

	var start, end int
	found := false
	typeErr := false
	for dec.More() {
		keyTok, err := dec.Token()
		if err != nil {
			return 0, 0, false
		}
		key, ok := keyTok.(string)
		if !ok {
			return 0, 0, false
		}
		var raw json.RawMessage
		if err := dec.Decode(&raw); err != nil {
			return 0, 0, false
		}
		// 键名匹配规则与 json.Unmarshal 一致：先精确匹配，匹配不到再按
		// 大小写不敏感匹配——所以 "Model"/"MODEL" 同样指向同一个字段。
		if !strings.EqualFold(key, "model") {
			continue
		}
		if len(raw) == 0 {
			return 0, 0, false
		}
		switch {
		case raw[0] == '"':
			// 字符串：覆盖当前值（重复键时最后一个生效）。
			e := int(dec.InputOffset())
			s := e - len(raw)
			if s < 0 || e > len(body) {
				return 0, 0, false
			}
			start, end, found = s, e, true
		case raw[0] == 'n':
			// null：json.Unmarshal 把它忽略（保留此前的值），这里同样跳过。
			continue
		default:
			// 数字/布尔/对象/数组：json.Unmarshal 会报类型错误，整个请求非法，
			// 不改写。
			typeErr = true
		}
	}
	// 顶层对象必须完整闭合：缺右括号、尾逗号等非法 JSON 一律不改写。
	if tok, err := dec.Token(); err != nil || tok != json.Delim('}') {
		return 0, 0, false
	}
	if typeErr {
		return 0, 0, false
	}
	return start, end, found
}
```

- [ ] **Step 4: 运行测试确认通过**

```powershell
cd D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias
go test ./modelalias/ -v
```

Expected: 全部 PASS。

- [ ] **Step 5: 跑一遍全量测试确认没打破别的包**

```powershell
cd D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias
go test ./...
```

Expected: 全部 `ok`。

- [ ] **Step 6: 提交**

```powershell
cd D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias
git add modelalias/modelalias.go modelalias/modelalias_test.go
git commit -m "feat(modelalias): add byte-preserving top-level model rewrite"
```

---

### Task 3: handler 接线

**Files:**
- Modify: `handler/proxy.go`（`ServeHTTP` 中平台解析之后、`httputil.NewSingleHostReverseProxy` 之前）
- Test: `handler/proxy_test.go`

**Interfaces:**
- Consumes:
  - `config.Platform.ModelAliases map[string]string`（Task 1 产出）
  - `modelalias.SetModel(body []byte, model string) []byte`（Task 2 产出）
- Produces: 无新导出符号。行为变化：命中平台别名表时，出站请求体顶层 `model` 被改写为上游真名。

**改写点的位置（重要）：** 在平台配置取到之后（`handler/proxy.go` 里 `m.Platform(platformID)` 成功之后）、构造 ReverseProxy 之前。改写必须发生在平台已知之后——别名表是**平台的**属性，不同平台的真名不同。

**长度同步的三处改动（实测得出；Task 3 评审后补充说明）：**
- `r.ContentLength = int64(len(新 body))` —— **必须**：出站的 `Content-Length` 由这个字段生成。
- `r.Header.Set("Content-Length", strconv.Itoa(len(新 body)))` —— **冗余**：
  `net/http` 出站时把请求头里的 `Content-Length` 排除在写入之外（`reqWriteExcludeHeader`），
  真正发给上游的 `Content-Length` 由上一行生成。保留它只为请求自洽、便于观测。
- `r.TransferEncoding = nil` —— **必须**：chunked 请求只设前两项不够，Go transport 里
  `TransferEncoding` 优先级高于 `ContentLength`，不清掉上游仍收到长度不明的流。

> Task 3 评审的变异测试结论：删掉 `r.ContentLength` 会让 handler 测试挂起并 FAIL，
> 删掉 `Content-Length` 头那一行测试仍全绿——两行不等价，注释不要写成「三处缺一不可」。
> 评审同时指出 `r.TransferEncoding = nil` 长期没有测试看守，已补 chunked 入站用例。

- [ ] **Step 1: 写失败的测试**

在 `handler/proxy_test.go` 末尾追加：

```go
// TestProxyHandler_RewritesModelByPlatformAlias 验证命中平台别名表时，
// 出站请求体顶层 model 被改写成上游真名，其余字段原样保留。
func TestProxyHandler_RewritesModelByPlatformAlias(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

	type captured struct {
		body          string
		contentLength int64
		headerCL      string
		transferEnc   []string
	}
	capturedCh := make(chan captured, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		capturedCh <- captured{
			body:          string(b),
			contentLength: r.ContentLength,
			headerCL:      r.Header.Get("Content-Length"),
			transferEnc:   r.TransferEncoding,
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			"intern-ai": {
				BaseURL: upstream.URL,
				APIKey:  "sk-upstream",
				ModelAliases: map[string]string{
					"deepseek-flash": "deepseek-v4.1-flash-1017",
				},
			},
		},
		Models: map[string][]string{
			"deepseek-flash": {"intern-ai"},
		},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	body := `{"model":"deepseek-flash","stream":true,"note":"a, b"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
	}

	got := <-capturedCh
	wantBody := `{"model":"deepseek-v4.1-flash-1017","stream":true,"note":"a, b"}`
	if got.body != wantBody {
		t.Errorf("expected upstream body %q, got %q", wantBody, got.body)
	}
	if got.contentLength != int64(len(wantBody)) {
		t.Errorf("expected ContentLength %d, got %d", len(wantBody), got.contentLength)
	}
	if got.headerCL != strconv.Itoa(len(wantBody)) {
		t.Errorf("expected Content-Length header %q, got %q", strconv.Itoa(len(wantBody)), got.headerCL)
	}
	if len(got.transferEnc) != 0 {
		t.Errorf("expected no Transfer-Encoding upstream, got %v", got.transferEnc)
	}
}

// TestProxyHandler_AllEndpointsRewriteModel 验证六个已支持端点都做模型名改写。
func TestProxyHandler_AllEndpointsRewriteModel(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

	capturedCh := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		capturedCh <- string(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			"up": {
				BaseURL:      upstream.URL,
				APIKey:       "sk-upstream",
				ModelAliases: map[string]string{"model-a": "upstream-model"},
			},
		},
		Models: map[string][]string{"model-a": {"up"}},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	paths := []string{
		"/v1/responses",
		"/v1/responses/input_tokens",
		"/v1/alpha/search",
		"/v1/chat/completions",
		"/v1/messages",
		"/v1/messages/count_tokens",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(`{"model":"model-a"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer client-key")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
			}
			got := <-capturedCh
			if !strings.Contains(got, `"model":"upstream-model"`) {
				t.Errorf("expected upstream model rewritten, got %q", got)
			}
		})
	}
}

// TestProxyHandler_NoAliasLeavesBodyUntouched 验证未配别名时，
// 上游收到的 body 与入站 body 逐字节相同（现有配置行为不变）。
func TestProxyHandler_NoAliasLeavesBodyUntouched(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

	capturedCh := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		capturedCh <- string(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			"up": {BaseURL: upstream.URL, APIKey: "sk-upstream"},
		},
		Models: map[string][]string{"model-a": {"up"}},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	body := "{\n  \"model\": \"model-a\",\n  \"x\": 1\n}"
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	got := <-capturedCh
	if got != body {
		t.Errorf("expected body unchanged %q, got %q", body, got)
	}
}

// TestProxyHandler_AliasMissLeavesBodyUntouched 验证别名表未命中该模型名时，
// 上游收到的 body 与入站 body 逐字节相同。
func TestProxyHandler_AliasMissLeavesBodyUntouched(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

	capturedCh := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		capturedCh <- string(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			"up": {
				BaseURL:      upstream.URL,
				APIKey:       "sk-upstream",
				ModelAliases: map[string]string{"other-model": "upstream-model"},
			},
		},
		Models: map[string][]string{"model-a": {"up"}},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	body := `{"model":"model-a","x":1}`
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	got := <-capturedCh
	if got != body {
		t.Errorf("expected body unchanged %q, got %q", body, got)
	}
}

// TestProxyHandler_AliasAppliesOnDefaultPlatform 验证走 [default].platform 兜底、
// 模型不在 [models] 里的请求同样会被改写——这是平台级别名表相对
// 「别名写在 [models] 里」方案多出来的能力。
func TestProxyHandler_AliasAppliesOnDefaultPlatform(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

	capturedCh := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		capturedCh <- string(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Default:     config.DefaultConfig{Platform: "up"},
		Platforms: map[string]config.Platform{
			"up": {
				BaseURL:      upstream.URL,
				APIKey:       "sk-upstream",
				ModelAliases: map[string]string{"unlisted-model": "upstream-model"},
			},
		},
		Models: map[string][]string{},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(`{"model":"unlisted-model"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	got := <-capturedCh
	if !strings.Contains(got, `"model":"upstream-model"`) {
		t.Errorf("expected upstream model rewritten on default platform, got %q", got)
	}
}
```

如果 `handler/proxy_test.go` 顶部还没 import `strconv`，补上：

```go
import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gjj2828/TinyProxyAPI/config"
	"github.com/gjj2828/TinyProxyAPI/limiter"
	"github.com/gjj2828/TinyProxyAPI/matcher"
	"github.com/gjj2828/TinyProxyAPI/routing"
)
```

- [ ] **Step 2: 运行测试确认失败**

```powershell
cd D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias
go test ./handler/ -run "TestProxyHandler_RewritesModelByPlatformAlias|TestProxyHandler_AllEndpointsRewriteModel|TestProxyHandler_NoAliasLeavesBodyUntouched|TestProxyHandler_AliasMissLeavesBodyUntouched|TestProxyHandler_AliasAppliesOnDefaultPlatform" -v
```

Expected: 前两个 FAIL（上游收到的仍是 `deepseek-flash` / `model-a`），后三个 PASS（未改写路径本来就原样转发）。

- [ ] **Step 3: 实现改写**

在 `handler/proxy.go` 的 `ServeHTTP` 中，找到平台配置取到之后的那段：

```go
	platform, ok := m.Platform(platformID)
	if !ok {
		...
		return
	}
```

在这段的 `return` 之后、限流那段之前插入：

```go
	// 上游模型名改写：平台可以声明「客户端可见模型名 → 上游真实模型名」的别名表。
	// 同一个客户端模型名打到不同上游时，各上游的真实模型名可能不同，
	// 由平台的别名表在转发前改写。未命中或新旧同名则原样转发——
	// 未配置别名的平台行为与改写功能上线前完全一致。
	if upstreamModel, ok := platform.ModelAliases[reqBody.Model]; ok && upstreamModel != reqBody.Model {
		newBody := modelalias.SetModel(bodyBytes, upstreamModel)
		r.Body = io.NopCloser(bytes.NewReader(newBody))
		// 长度同步有两处是必须的：
		//   - ContentLength 字段：出站 Content-Length 由它生成；
		//   - TransferEncoding 必须清空——Go transport 里 TransferEncoding 的优先级
		//     高于 ContentLength，chunked 请求不清它，上游收到的是长度不明的流。
		// Content-Length 头在出站时会被 net/http 排除（reqWriteExcludeHeader），
		// 设置它只为请求自洽、便于观测，不影响上游收到什么。
		r.ContentLength = int64(len(newBody))
		r.Header.Set("Content-Length", strconv.Itoa(len(newBody)))
		r.TransferEncoding = nil
	}
```

并在 import 块加入：

```go
	"strconv"
```

和：

```go
	"github.com/gjj2828/TinyProxyAPI/modelalias"
```

**注意**：`bodyBytes` 变量在 `ServeHTTP` 里已经存在（读 body 时赋的值），不需要额外读取。
改写后 `r.Body` 被替换成新 reader；`r.Body` 原本在解析完 `model` 后被恢复为
`io.NopCloser(bytes.NewReader(bodyBytes))`，这里替换成改写后的内容即可。

- [ ] **Step 4: 运行测试确认通过**

```powershell
cd D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias
go test ./handler/ -v
```

Expected: 新增五个测试全部 PASS，原有 handler 测试全部 PASS。

- [ ] **Step 5: 跑全量测试**

```powershell
cd D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias
go test ./...
```

Expected: 全部 `ok`。

- [ ] **Step 6: 提交**

```powershell
cd D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias
git add handler/proxy.go handler/proxy_test.go
git commit -m "feat(handler): rewrite model to upstream name by platform alias"
```

---

### Task 4: 文档同步

**Files:**
- Modify: `README.md`（在「多平台顺序轮询」小节之后新增小节）
- Modify: `README_EN.md`（对应位置新增英文小节）
- Modify: `config.toml.example`（在 `[platforms]` 段之后新增注释示例）

**Interfaces:**
- Consumes: Task 1 的配置语法（`model_aliases` 挂在 `[platforms]` 段内）
- Produces: 无代码符号。

**全局约束提醒（`AGENTS.md`）：** 两个 README 都要改，中文改完记得改英文版。

- [ ] **Step 1: 改 `config.toml.example`**

在 `[platforms]` 段（`"relay" = {...}` 那行）之后、`# 通用映射` 注释之前插入：

```toml
# 可选：model_aliases = 该平台的「客户端模型名 → 上游真实模型名」别名表。
# 客户端请求的模型名在 [models] 里命中、路由到本平台后，转发前会把请求体
# 顶层的 model 字段改写成这里的值。客户端看到的名字保持不变。
# 键 = 客户端可见的模型名，值 = 上游真实模型名。
# 未命中、或新旧同名时原样转发；别名表只影响本平台。
# 需要时取消注释并换成你自己的映射：
#
# [platforms.intern-ai]
# base_url = "https://discovery-api.intern-ai.org.cn"
# api_key = "your-intern-ai-key"
#
# [platforms.intern-ai.model_aliases]
# "deepseek-flash" = "deepseek-v4.1-flash-1017"
```

- [ ] **Step 2: 改 `README.md`**

在 `README.md` 的「### 多平台顺序轮询」小节结束后（`> ⚠️ **TOML 坑**` 那一段之前）插入：

```markdown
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
- **只改顶层 `model` 字段**，其余字段逐字节原样保留；六个端点
  （`/v1/responses`、`/v1/responses/input_tokens`、`/v1/alpha/search`、
  `/v1/chat/completions`、`/v1/messages`、`/v1/messages/count_tokens`）统一适用。
- **响应体不改写**：上游返回的 `"model":"deepseek-v4.1-flash-1017"` 原样给客户端。
  `GET /v1/models` 列出的也是客户端可见名，不暴露上游真名。
- **请求日志记的是原始入站 body**（客户端发的名字），改写只发生在出站方向。
```

- [ ] **Step 3: 改 `README_EN.md`**

在 `README_EN.md` 的对应位置（多平台轮询小节之后）插入英文版：

```markdown
### Upstream Model Name Rewriting (Model Aliases)

The same client-side model name may map to different real model names on
different upstreams. A platform can declare an alias table
"client model name -> upstream real model name"; the proxy rewrites the
top-level `model` field of the request body before forwarding, so clients
(Codex CLI, SDKs, ...) keep using a stable name and never need to track
upstream renames.

```toml
[platforms.intern-ai]
base_url = "https://discovery-api.intern-ai.org.cn"
api_key = "your-intern-ai-key"

[platforms.intern-ai.model_aliases]
"deepseek-flash" = "deepseek-v4.1-flash-1017"

[models]
"deepseek-flash" = "intern-ai"
```

- **The alias table lives under the platform** and only affects requests routed to
  that platform. With round-robin, whichever platform is picked uses that
  platform's table.
- **Alias lookup is independent of the routing source**: protocol overrides
  (`[models.<protocol>]`), the generic map (`[models]`) and the default-platform
  fallback (`[default].platform`) all use the same per-platform table.
- **A miss is not an error**: if the model is not in the table, or the mapped name
  equals the original, the body is forwarded unchanged. Platforms without
  `model_aliases` behave exactly as before this feature existed.
- **Only the top-level `model` field is rewritten**; every other byte of the body
  is preserved. It applies to all six endpoints (`/v1/responses`,
  `/v1/responses/input_tokens`, `/v1/alpha/search`, `/v1/chat/completions`,
  `/v1/messages`, `/v1/messages/count_tokens`).
- **Responses are not rewritten**: the upstream `"model":"deepseek-v4.1-flash-1017"`
  reaches the client as-is. `GET /v1/models` also lists client-visible names and
  never exposes upstream names.
- **The request log records the original inbound body** (the name the client
  sent); the rewrite happens only on the outbound side.
```

- [ ] **Step 4: 确认两个 README 结构一致**

```powershell
cd D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias
Select-String -Path README.md -Pattern "上游模型名改写"
Select-String -Path README_EN.md -Pattern "Upstream Model Name Rewriting"
```

Expected: 两个命令各输出一行匹配（README.md 一行、README_EN.md 一行）。

- [ ] **Step 5: 提交**

```powershell
cd D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias
git add README.md README_EN.md config.toml.example
git commit -m "docs: document upstream model alias rewriting"
```

---

### Task 5: 构建与隔离验收

**Files:**
- 无代码改动（构建产物 `TinyProxyAPI.exe` 不入库）

**Interfaces:**
- Consumes: Task 1-4 的全部改动
- Produces: 无新符号。产出是「确认功能可用」这个结论。

**全局约束（`AGENTS.md`）：**
- `:3178` 归在用的主实例，验收用 `:3179`。
- 验收配置从主工作区拷真配置，**只改 `[server]` 的 `addr`**，其余一律不动。
- 改端口必须显式 UTF-8 读写，不能用 `Get-Content | Set-Content` 管道。
- `TINYPROXYAPI_HOME` 隔离 state 与日志，放在 `%TEMP%` 下（放 worktree 内会污染 `git status`）。
- 不得中断已在跑的实例。
- 构建走 `build.cmd`；`build.ps1` 结尾的 `icacls` 那步不能删。

- [ ] **Step 1: 构建**

```powershell
cd D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias
.\build.cmd
```

Expected: 编译成功，生成 `TinyProxyAPI.exe`。

若 `icacls` 报 `Access is denied`：这是低完整性 shell 的限制（`AGENTS.md` 已说明），
脚本会给出警告。**不要删掉 `icacls` 那一步**，也不要改目录的完整性标签。
在普通 PowerShell（Medium IL）里重新执行 `.\build.cmd` 即可。

- [ ] **Step 2: 确认端口未被占用**

```powershell
netstat -ano | findstr :3179
```

Expected: 无输出（端口空闲）。若已被占用，**换端口**（`:3180`、`:3181`……），不要抢占用中的端口。

- [ ] **Step 3: 拷贝真配置并只改端口**

```powershell
$src = "D:\Documents\Projects\TinyProxyAPI\config.toml"
$dst = "D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias\config.toml"
$t = [IO.File]::ReadAllText($src, [Text.Encoding]::UTF8).Replace('addr = ":3178"', 'addr = ":3179"')
[IO.File]::WriteAllText($dst, $t, (New-Object Text.UTF8Encoding($false)))
Select-String -Path $dst -Pattern 'addr = '
```

Expected: 输出 `addr = ":3179"`。确认文件里其它内容与主工作区一致。

- [ ] **Step 4: 在验收配置里加一个别名（验证用）**

在 worktree 的 `config.toml` 的 `[platforms]` 段里，给某个真实平台加一行别名。
用显式 UTF-8 追加，**不要用 `Add-Content` 管道**（默认编码会破坏中文注释）：

```powershell
$dst = "D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias\config.toml"
$t = [IO.File]::ReadAllText($dst, [Text.Encoding]::UTF8)
$t = $t.Replace('"intern-ai" = { base_url = "https://discovery-api.intern-ai.org.cn", api_key = "your-intern-ai-key" }', '"intern-ai" = { base_url = "https://discovery-api.intern-ai.org.cn", api_key = "your-intern-ai-key", model_aliases = { "deepseek-flash" = "deepseek-v4.1-flash-1017" } }')
[IO.File]::WriteAllText($dst, $t, (New-Object Text.UTF8Encoding($false)))
Select-String -Path $dst -Pattern 'model_aliases'
```

Expected: 输出一行含 `model_aliases` 的匹配。

若主工作区 `config.toml` 里没有 `intern-ai` 这个平台 id，**改用你实际存在的某个平台 id**，
把它写成 `"<平台id>" = { ... 原有字段 ..., model_aliases = { "deepseek-flash" = "deepseek-v4.1-flash-1017" } }`。
该步骤只做一次，验收完不必保留。

- [ ] **Step 5: 启动隔离实例**

```powershell
$env:TINYPROXYAPI_HOME = "$env:TEMP\tinyproxyapi\model-alias"
cd D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias
Start-Process .\TinyProxyAPI.exe
Start-Sleep -Seconds 2
netstat -ano | findstr :3179
```

Expected: `netstat` 输出 `:3179 ... LISTENING`，说明实例起来了。

- [ ] **Step 6: 验证别名改写生效**

先看该平台对应的客户端模型名在验收配置里长什么样（下面用 `deepseek-flash` 举例，
实际以你配置里的 `[models]` 键为准）：

```powershell
$body = '{"model":"deepseek-flash","input":"hi"}'
Invoke-WebRequest -Uri "http://localhost:3179/v1/responses" -Method Post -Headers @{Authorization = "Bearer <你配置里的客户端key>"} -ContentType "application/json" -Body $body -UseBasicParsing | Select-Object -ExpandProperty Content
```

Expected: 上游若接受该真名，返回上游的正常响应（而不是「模型不存在」类错误）。

**这一步的判据说明**：代理侧的正确性由 Task 3 的集成测试证明（捕获上游请求，
断言出站 body 里的 model 是真名）。此处的真实上游调用只作冒烟验证——
上游是否接受这个真名属于上游行为，不是代理能保证的事。若上游报模型不存在，
请先确认上游的真实模型名拼写是否正确。

- [ ] **Step 7: 验证未命中别名时请求体不变**

```powershell
$body = '{"model":"<一个不在别名表里的模型名>","input":"hi"}'
Invoke-WebRequest -Uri "http://localhost:3179/v1/responses" -Method Post -Headers @{Authorization = "Bearer <你配置里的客户端key>"} -ContentType "application/json" -Body $body -UseBasicParsing | Select-Object -ExpandProperty Content
```

Expected: 请求被路由到默认平台或对应平台；上游收到的是原始模型名。

- [ ] **Step 8: 确认主实例未受影响**

```powershell
netstat -ano | findstr :3178
```

Expected: `:3178` 仍在 LISTENING——主实例没有被中断。

- [ ] **Step 9: 停止验收实例**

```powershell
Get-Process TinyProxyAPI | Where-Object { $_.Path -like "*\.worktrees\model-alias\*" } | Stop-Process
```

Expected: 验收进程退出。**只停 worktree 里的那个**，主实例（`:3178`）继续运行。

确认：

```powershell
netstat -ano | findstr :3179
netstat -ano | findstr :3178
```

Expected: `:3179` 无输出（已停），`:3178` 仍 LISTENING。

- [ ] **Step 10: 清理验收配置**

worktree 里的 `config.toml` 是拷贝来的真配置（含真实 key），**不要提交**。

```powershell
cd D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias
git status --short
```

Expected: 只有 `?? config.toml`（未跟踪）。确认 `.gitignore` 已忽略它；若没有，
删除该文件而不是提交它：

```powershell
Remove-Item .\config.toml
```

同时清理 `%TEMP%\tinyproxyapi\model-alias` 目录（可选）：

```powershell
Remove-Item -Recurse -Force "$env:TEMP\tinyproxyapi\model-alias" -ErrorAction SilentlyContinue
```

- [ ] **Step 11: 提交 worktree 分支**

```powershell
cd D:\Documents\Projects\TinyProxyAPI\.worktrees\model-alias
git status --short
git log --oneline master..HEAD
```

Expected: 工作区干净（没有未提交的源码改动），领先 master 四个提交
（config / modelalias / handler / docs）。

**不要自动合并到 master**——由用户 review 后决定。

---

## 自查记录

- **规格覆盖**：设计文档的每一节都落到了任务上——
  配置语法与校验（Task 1）、改写点与顺序（Task 3）、
  字节保留的改写手法（Task 2）、Content-Length 与 TransferEncoding 同步（Task 3 Step 3，
  附实测依据）、行为边界表（Task 2 的 NoOp 用例 + Task 3 的未命中用例）、
  与请求日志/失败日志/`/v1/models` 的关系（Task 4 文档说明）、
  测试清单（Task 1/2/3）、文档三处同步（Task 4）、交付顺序与 worktree 约定（Task 0/5）。
- **占位符扫描**：无 TBD/TODO；所有代码步骤给出完整可粘贴的代码。
- **类型一致性**：`config.Platform.ModelAliases`（Task 1 定义）→ Task 3 读取；
  `modelalias.SetModel(body []byte, model string) []byte`（Task 2 定义）→ Task 3 调用；
  Task 3 的测试用 `config.DefaultConfig{Platform: "up"}` 构造默认平台兜底，
  与 `config/loader.go` 里 `DefaultConfig` 的既有字段一致。
- **实测支撑**：偏移拼接（保字节）、TOML 两种写法合法、
  `TransferEncoding` 优先级高于 `ContentLength`——三项均在写计划前用探针程序验证过。
