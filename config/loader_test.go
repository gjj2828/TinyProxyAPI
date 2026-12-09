// config/loader_test.go
package config

import (
	"os"
	"slices"
	"strings"
	"testing"
)

func TestLoadConfig(t *testing.T) {
	content := `
allowed_keys = ["key-001", "key-002", "key-003"]

[server]
addr = ":3178"

[default]
platform = "openai"

[platforms]
"openai" = { base_url = "https://api.openai.com", api_key = "sk-test" }

[models]
"gpt-4o" = "openai"
`
	tmpfile, err := os.CreateTemp("", "config-*.toml")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpfile.Name())

	if _, err := tmpfile.WriteString(content); err != nil {
		t.Fatal(err)
	}
	tmpfile.Close()

	cfg, err := LoadConfig(tmpfile.Name())
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}

	if cfg.Server.Addr != ":3178" {
		t.Errorf("expected addr :3178, got %s", cfg.Server.Addr)
	}
	if cfg.Default.Platform != "openai" {
		t.Errorf("expected default platform openai, got %s", cfg.Default.Platform)
	}
	if cfg.Platforms["openai"].BaseURL != "https://api.openai.com" {
		t.Errorf("expected openai base_url https://api.openai.com, got %s", cfg.Platforms["openai"].BaseURL)
	}
	if !slices.Equal(cfg.Models["gpt-4o"], []string{"openai"}) {
		t.Errorf("expected gpt-4o -> [openai], got %v", cfg.Models["gpt-4o"])
	}
	if len(cfg.AllowedKeys) != 3 {
		t.Errorf("expected 3 allowed keys, got %d", len(cfg.AllowedKeys))
	}
	if cfg.AllowedKeys[0] != "key-001" {
		t.Errorf("expected first allowed key key-001, got %s", cfg.AllowedKeys[0])
	}
}

func TestLoadConfig_ModelsByProtocol(t *testing.T) {
	content := `
[platforms]
"zn" = { base_url = "https://zn.example.com", api_key = "sk-zn" }
"anthropic" = { base_url = "https://api.anthropic.com", api_key = "sk-ant" }

# 通用映射（向后兼容的扁平写法）
[models]
"gpt-5" = "zn"
"gpt-4o" = "zn"

# 协议级覆盖
[models.openai]
"gpt-5" = "anthropic"

[models.anthropic]
"claude-sonnet-4" = "anthropic"
`
	tmpfile, err := os.CreateTemp("", "config-*.toml")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpfile.Name())
	if _, err := tmpfile.WriteString(content); err != nil {
		t.Fatal(err)
	}
	tmpfile.Close()

	cfg, err := LoadConfig(tmpfile.Name())
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}

	// 扁平写法进入 Models（单值归一化为单元素列表）
	if !slices.Equal(cfg.Models["gpt-5"], []string{"zn"}) {
		t.Errorf("expected models.gpt-5 -> [zn], got %v", cfg.Models["gpt-5"])
	}
	if !slices.Equal(cfg.Models["gpt-4o"], []string{"zn"}) {
		t.Errorf("expected models.gpt-4o -> [zn], got %v", cfg.Models["gpt-4o"])
	}
	// 协议覆盖进入 ModelsByProtocol
	if !slices.Equal(cfg.ModelsByProtocol["openai"]["gpt-5"], []string{"anthropic"}) {
		t.Errorf("expected models.openai.gpt-5 -> [anthropic], got %v", cfg.ModelsByProtocol["openai"]["gpt-5"])
	}
	if !slices.Equal(cfg.ModelsByProtocol["anthropic"]["claude-sonnet-4"], []string{"anthropic"}) {
		t.Errorf("expected models.anthropic.claude-sonnet-4 -> [anthropic], got %v", cfg.ModelsByProtocol["anthropic"]["claude-sonnet-4"])
	}
	// 协议覆盖不应污染通用映射
	if _, ok := cfg.Models["claude-sonnet-4"]; ok {
		t.Errorf("did not expect claude-sonnet-4 in flat Models")
	}
}

func TestLoadConfig_PlatformRPM(t *testing.T) {
	content := `
[platforms]
"limited" = { base_url = "https://a.example.com", api_key = "sk-a", rpm = 60 }
"unlimited" = { base_url = "https://b.example.com", api_key = "sk-b" }
`
	tmpfile, err := os.CreateTemp("", "config-*.toml")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpfile.Name())
	if _, err := tmpfile.WriteString(content); err != nil {
		t.Fatal(err)
	}
	tmpfile.Close()

	cfg, err := LoadConfig(tmpfile.Name())
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}
	if got := cfg.Platforms["limited"].RPM; got != 60 {
		t.Errorf("期望 limited 的 rpm=60，实际 %d", got)
	}
	if got := cfg.Platforms["unlimited"].RPM; got != 0 {
		t.Errorf("缺省 rpm 应为 0，实际 %d", got)
	}
}

func TestLoadConfig_NegativeRPMFails(t *testing.T) {
	content := `
[platforms]
"bad" = { base_url = "https://a.example.com", api_key = "sk-a", rpm = -1 }
`
	tmpfile, err := os.CreateTemp("", "config-*.toml")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpfile.Name())
	if _, err := tmpfile.WriteString(content); err != nil {
		t.Fatal(err)
	}
	tmpfile.Close()

	if _, err := LoadConfig(tmpfile.Name()); err == nil {
		t.Fatal("rpm 为负数时 LoadConfig 应报错")
	}
}

// TestLoadConfig_ModelPlatformLists 验证 [models] 与 [models.<protocol>] 的值
// 兼容单值字符串与候选列表两种写法，且列表顺序严格保留。
func TestLoadConfig_ModelPlatformLists(t *testing.T) {
	content := `
[models]
"single" = "p1"
"list" = ["p1", "p2", "p3"]

[models.openai]
"protocol-list" = ["q1", "q2"]
`
	tmpfile, err := os.CreateTemp("", "config-*.toml")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpfile.Name())
	if _, err := tmpfile.WriteString(content); err != nil {
		t.Fatal(err)
	}
	tmpfile.Close()

	cfg, err := LoadConfig(tmpfile.Name())
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}

	if !slices.Equal(cfg.Models["single"], []string{"p1"}) {
		t.Errorf("单值写法应解析为单元素列表 [p1]，实际 %v", cfg.Models["single"])
	}
	if !slices.Equal(cfg.Models["list"], []string{"p1", "p2", "p3"}) {
		t.Errorf("列表顺序应严格为 p1,p2,p3，实际 %v", cfg.Models["list"])
	}
	if !slices.Equal(cfg.ModelsByProtocol["openai"]["protocol-list"], []string{"q1", "q2"}) {
		t.Errorf("协议列表顺序应严格为 q1,q2，实际 %v", cfg.ModelsByProtocol["openai"]["protocol-list"])
	}
}

// TestLoadConfig_ProtocolModelPlatformLists 验证协议子表内的值同样接受
// 单值字符串与候选列表两种写法，且不污染通用映射。
func TestLoadConfig_ProtocolModelPlatformLists(t *testing.T) {
	content := `
[models.openai]
"single" = "q1"
"list" = ["q1", "q2"]
`
	tmpfile, err := os.CreateTemp("", "config-*.toml")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpfile.Name())
	if _, err := tmpfile.WriteString(content); err != nil {
		t.Fatal(err)
	}
	tmpfile.Close()

	cfg, err := LoadConfig(tmpfile.Name())
	if err != nil {
		t.Fatalf("LoadConfig failed: %v", err)
	}

	if !slices.Equal(cfg.ModelsByProtocol["openai"]["single"], []string{"q1"}) {
		t.Errorf("协议子表单值写法应解析为 [q1]，实际 %v", cfg.ModelsByProtocol["openai"]["single"])
	}
	if !slices.Equal(cfg.ModelsByProtocol["openai"]["list"], []string{"q1", "q2"}) {
		t.Errorf("协议子表列表顺序应严格为 q1,q2，实际 %v", cfg.ModelsByProtocol["openai"]["list"])
	}
	// 协议子表不应污染通用映射
	if _, ok := cfg.Models["single"]; ok {
		t.Errorf("协议子表条目不应出现在通用 Models 中")
	}
	if _, ok := cfg.Models["list"]; ok {
		t.Errorf("协议子表条目不应出现在通用 Models 中")
	}
}

// TestLoadConfig_EmptyModelPlatformListFails 验证空候选列表被拒绝，
// 且协议子表的错误前缀是 [models.<protocol>]。
func TestLoadConfig_EmptyModelPlatformListFails(t *testing.T) {
	cases := []struct {
		name      string
		content   string
		wantInErr string
	}{
		{
			name: "generic",
			content: `[models]
"list" = []
`,
			wantInErr: "[models].list",
		},
		{
			name: "protocol",
			content: `[models.openai]
"list" = []
`,
			wantInErr: "[models.openai].list",
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tmpfile, err := os.CreateTemp("", "config-*.toml")
			if err != nil {
				t.Fatal(err)
			}
			defer os.Remove(tmpfile.Name())
			if _, err := tmpfile.WriteString(tc.content); err != nil {
				t.Fatal(err)
			}
			tmpfile.Close()

			if _, err := LoadConfig(tmpfile.Name()); err == nil {
				t.Fatalf("空候选列表应报错")
			} else {
				if !strings.Contains(err.Error(), tc.wantInErr) {
					t.Errorf("错误应包含 %q，实际 %v", tc.wantInErr, err)
				}
				if !strings.Contains(err.Error(), "non-empty array") {
					t.Errorf("错误应包含 non-empty array，实际 %v", err)
				}
			}
		})
	}
}

// TestLoadConfig_EmptyModelPlatformIDFails 验证候选列表中的空字符串元素被拒绝。
func TestLoadConfig_EmptyModelPlatformIDFails(t *testing.T) {
	content := `
[models]
"list" = ["", "p2"]
`
	tmpfile, err := os.CreateTemp("", "config-*.toml")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpfile.Name())
	if _, err := tmpfile.WriteString(content); err != nil {
		t.Fatal(err)
	}
	tmpfile.Close()

	if _, err := LoadConfig(tmpfile.Name()); err == nil {
		t.Fatal("空 platform id 元素应报错")
	} else {
		if !strings.Contains(err.Error(), "[models].list") {
			t.Errorf("错误应包含 [models].list，实际 %v", err)
		}
		if !strings.Contains(err.Error(), "platform id must not be empty") {
			t.Errorf("错误应包含 platform id must not be empty，实际 %v", err)
		}
	}
}

// TestLoadConfig_InvalidModelPlatformListElementFails 验证候选列表中的非字符串元素被拒绝。
func TestLoadConfig_InvalidModelPlatformListElementFails(t *testing.T) {
	content := `
[models]
"list" = ["p1", 42]
`
	tmpfile, err := os.CreateTemp("", "config-*.toml")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpfile.Name())
	if _, err := tmpfile.WriteString(content); err != nil {
		t.Fatal(err)
	}
	tmpfile.Close()

	if _, err := LoadConfig(tmpfile.Name()); err == nil {
		t.Fatal("非字符串元素应报错")
	} else {
		if !strings.Contains(err.Error(), "[models].list") {
			t.Errorf("错误应包含 [models].list，实际 %v", err)
		}
		if !strings.Contains(err.Error(), "platform id string") {
			t.Errorf("错误应包含 platform id string，实际 %v", err)
		}
	}
}

// TestLoadConfig_WrongTypeModelScalarFails 验证顶层 [models] 条目值为不受支持的
// 标量类型（如整数）时加载失败，且错误指向该条目及其类型。
func TestLoadConfig_WrongTypeModelScalarFails(t *testing.T) {
	content := `
[models]
"m" = 42
`
	tmpfile, err := os.CreateTemp("", "config-*.toml")
	if err != nil {
		t.Fatal(err)
	}
	defer os.Remove(tmpfile.Name())
	if _, err := tmpfile.WriteString(content); err != nil {
		t.Fatal(err)
	}
	tmpfile.Close()

	if _, err := LoadConfig(tmpfile.Name()); err == nil {
		t.Fatal("不受支持的标量类型应报错")
	} else {
		if !strings.Contains(err.Error(), `[models] entry "m"`) {
			t.Errorf("错误应包含 [models] entry \"m\"，实际 %v", err)
		}
		if !strings.Contains(err.Error(), "unsupported value type") {
			t.Errorf("错误应包含 unsupported value type，实际 %v", err)
		}
	}
}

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
