// matcher/matcher_test.go
package matcher

import (
	"slices"
	"testing"

	"github.com/gjj2828/TinyProxyAPI/config"
	"github.com/gjj2828/TinyProxyAPI/routing"
)

func TestMatcher_Match(t *testing.T) {
	cfg := &config.Config{
		Default: config.DefaultConfig{
			Platform: "openai",
		},
		Platforms: map[string]config.Platform{
			"openai": {BaseURL: "https://api.openai.com", APIKey: "sk-test"},
		},
		Models: map[string][]string{
			"gpt-4o": {"openai"},
		},
	}

	m := NewMatcher(cfg)

	// 精确匹配：通用映射返回原顺序候选列表
	route, err := m.Match("responses", "gpt-4o")
	if err != nil {
		t.Fatalf("expected match for gpt-4o, got error: %v", err)
	}
	if !slices.Equal(route.PlatformIDs, []string{"openai"}) {
		t.Errorf("expected candidates [openai], got %v", route.PlatformIDs)
	}
	p, ok := m.Platform(route.PlatformIDs[0])
	if !ok {
		t.Fatalf("Platform lookup failed for openai")
	}
	if p.BaseURL != "https://api.openai.com" {
		t.Errorf("expected https://api.openai.com, got %s", p.BaseURL)
	}

	// 模型无映射时回退默认平台
	route, err = m.Match("responses", "unknown-model")
	if err != nil {
		t.Fatalf("expected fallback match, got error: %v", err)
	}
	if route.Source != routing.SourceDefault {
		t.Errorf("expected source default, got %s", route.Source)
	}
	p, ok = m.Platform(route.PlatformIDs[0])
	if !ok {
		t.Fatalf("Platform lookup failed for default platform")
	}
	if p.APIKey != "sk-test" {
		t.Errorf("expected sk-test, got %s", p.APIKey)
	}
}

func TestMatcher_MatchProtocolOverride(t *testing.T) {
	cfg := &config.Config{
		Platforms: map[string]config.Platform{
			"zn":        {BaseURL: "https://zn.example.com", APIKey: "sk-zn"},
			"anthropic": {BaseURL: "https://api.anthropic.com", APIKey: "sk-ant"},
		},
		// 通用映射：同名模型默认走 zn
		Models: map[string][]string{
			"gpt-5": {"zn"},
		},
		// 协议覆盖：openai 协议下 gpt-5 改走 anthropic 平台
		ModelsByProtocol: map[string]map[string][]string{
			"openai": {"gpt-5": {"anthropic"}},
		},
	}

	m := NewMatcher(cfg)

	// 未覆盖的协议 → 通用映射
	route, err := m.Match("responses", "gpt-5")
	if err != nil {
		t.Fatalf("expected match for responses/gpt-5, got error: %v", err)
	}
	if route.Source != routing.SourceGeneric {
		t.Errorf("expected source generic, got %s", route.Source)
	}
	p, ok := m.Platform(route.PlatformIDs[0])
	if !ok {
		t.Fatal("Platform lookup failed for zn")
	}
	if p.BaseURL != "https://zn.example.com" {
		t.Errorf("expected zn platform, got %s", p.BaseURL)
	}

	// 覆盖的协议 → 专用映射优先
	route, err = m.Match("openai", "gpt-5")
	if err != nil {
		t.Fatalf("expected match for openai/gpt-5, got error: %v", err)
	}
	if route.Source != routing.SourceProtocol {
		t.Errorf("expected source protocol, got %s", route.Source)
	}
	p, ok = m.Platform(route.PlatformIDs[0])
	if !ok {
		t.Fatal("Platform lookup failed for anthropic")
	}
	if p.BaseURL != "https://api.anthropic.com" {
		t.Errorf("expected anthropic platform, got %s", p.BaseURL)
	}
}

func TestMatcher_GetAllowedKeys(t *testing.T) {
	cfg := &config.Config{
		Default: config.DefaultConfig{
			Platform: "openai",
		},
		AllowedKeys: []string{"key-001", "key-002", "key-003"},
		Platforms: map[string]config.Platform{
			"openai": {BaseURL: "https://api.openai.com", APIKey: "sk-test"},
		},
		Models: map[string][]string{
			"gpt-4o": {"openai"},
		},
	}

	m := NewMatcher(cfg)

	keys := m.GetAllowedKeys()
	if len(keys) != 3 {
		t.Fatalf("expected 3 allowed keys, got %d", len(keys))
	}
	if keys[0] != "key-001" || keys[1] != "key-002" || keys[2] != "key-003" {
		t.Errorf("expected [key-001, key-002, key-003], got %v", keys)
	}
}

// 通用映射返回 SourceGeneric：候选列表保持原顺序，并携带配置修订号。
func TestMatcherMatchReturnsGenericSource(t *testing.T) {
	cfg := &config.Config{
		Revision: 7,
		Platforms: map[string]config.Platform{
			"p1": {BaseURL: "https://p1.example.com", APIKey: "sk-1"},
			"p2": {BaseURL: "https://p2.example.com", APIKey: "sk-2"},
		},
		Models: map[string][]string{
			"m": {"p1", "p2"},
		},
	}
	m := NewMatcher(cfg)

	route, err := m.Match("responses", "m")
	if err != nil {
		t.Fatalf("expected match, got error: %v", err)
	}
	if route.Source != routing.SourceGeneric {
		t.Errorf("expected source generic, got %s", route.Source)
	}
	if !slices.Equal(route.PlatformIDs, []string{"p1", "p2"}) {
		t.Errorf("候选应保持原顺序 [p1 p2]，实际 %v", route.PlatformIDs)
	}
	if route.Revision != 7 {
		t.Errorf("expected revision 7, got %d", route.Revision)
	}
}

// 协议专用映射优先于同名通用映射，并返回 SourceProtocol。
func TestMatcherMatchReturnsProtocolSource(t *testing.T) {
	cfg := &config.Config{
		Revision: 3,
		Models: map[string][]string{
			"m": {"g1", "g2"},
		},
		ModelsByProtocol: map[string]map[string][]string{
			"openai": {"m": {"o1", "o2"}},
		},
	}
	m := NewMatcher(cfg)

	route, err := m.Match("openai", "m")
	if err != nil {
		t.Fatalf("expected match, got error: %v", err)
	}
	if route.Source != routing.SourceProtocol {
		t.Errorf("expected source protocol, got %s", route.Source)
	}
	if !slices.Equal(route.PlatformIDs, []string{"o1", "o2"}) {
		t.Errorf("应取协议专用列表，实际 %v", route.PlatformIDs)
	}
	if route.Revision != 3 {
		t.Errorf("expected revision 3, got %d", route.Revision)
	}

	// 没有专用映射的协议仍走通用映射
	route, err = m.Match("anthropic", "m")
	if err != nil {
		t.Fatalf("expected match, got error: %v", err)
	}
	if route.Source != routing.SourceGeneric {
		t.Errorf("expected source generic, got %s", route.Source)
	}
	if !slices.Equal(route.PlatformIDs, []string{"g1", "g2"}) {
		t.Errorf("应取通用列表，实际 %v", route.PlatformIDs)
	}
}

// 无模型映射但有默认平台时，返回 SourceDefault 与单一候选 [defaultID]。
func TestMatcherMatchReturnsDefaultSource(t *testing.T) {
	cfg := &config.Config{
		Revision: 5,
		Default:  config.DefaultConfig{Platform: "p1"},
	}
	m := NewMatcher(cfg)

	route, err := m.Match("responses", "unknown-model")
	if err != nil {
		t.Fatalf("expected fallback match, got error: %v", err)
	}
	if route.Source != routing.SourceDefault {
		t.Errorf("expected source default, got %s", route.Source)
	}
	if !slices.Equal(route.PlatformIDs, []string{"p1"}) {
		t.Errorf("候选应为默认平台 [p1]，实际 %v", route.PlatformIDs)
	}
	if route.Revision != 5 {
		t.Errorf("expected revision 5, got %d", route.Revision)
	}

	// 既无映射也无默认平台 → ErrModelNotConfigured
	empty := NewMatcher(&config.Config{})
	if _, err := empty.Match("openai", "m"); err != ErrModelNotConfigured {
		t.Errorf("无映射且无默认平台应返回 ErrModelNotConfigured，实际 %v", err)
	}
}

// Platform 返回的配置副本必须填充 ID，且不得回写共享配置。
func TestMatcherPlatformFillsIDWithoutMutatingConfig(t *testing.T) {
	cfg := &config.Config{
		Platforms: map[string]config.Platform{
			"p1": {BaseURL: "https://p1.example.com", APIKey: "sk-1"},
		},
	}
	m := NewMatcher(cfg)

	p, ok := m.Platform("p1")
	if !ok {
		t.Fatal("Platform p1 应存在")
	}
	if p.ID != "p1" {
		t.Errorf("期望返回副本的 ID=p1，实际 %q", p.ID)
	}
	if p.BaseURL != "https://p1.example.com" {
		t.Errorf("期望保留 BaseURL，实际 %q", p.BaseURL)
	}
	// 返回的是副本：填充 ID 不能回写进共享配置，
	// 否则并发请求会共享同一份可变状态。
	if cfg.Platforms["p1"].ID != "" {
		t.Errorf("期望共享配置中的 ID 保持为空，实际 %q", cfg.Platforms["p1"].ID)
	}

	if _, ok := m.Platform("nope"); ok {
		t.Error("未知平台 ID 应返回 ok=false")
	}
}

// GetModels 对多平台模型返回完整候选列表；
// 同一模型同时有通用与协议映射时，通用列表胜出（与现有展示规则一致）。
func TestMatcherGetModelsReturnsListsAndPrefersGeneric(t *testing.T) {
	cfg := &config.Config{
		Models: map[string][]string{
			"multi": {"p1", "p2", "p3"},
			"both":  {"g1"},
		},
		ModelsByProtocol: map[string]map[string][]string{
			"openai": {"both": {"o1", "o2"}},
		},
	}
	m := NewMatcher(cfg)

	got := m.GetModels()
	if !slices.Equal(got["multi"], []string{"p1", "p2", "p3"}) {
		t.Errorf("多平台模型应返回完整列表，实际 %v", got["multi"])
	}
	if !slices.Equal(got["both"], []string{"g1"}) {
		t.Errorf("同名模型同时有通用与协议映射时，通用列表应胜出，实际 %v", got["both"])
	}
	if len(got) != 2 {
		t.Errorf("期望共 2 个模型，实际 %d", len(got))
	}
	// 返回切片副本：修改结果不得影响配置快照
	got["both"] = append(got["both"], "zzz")
	if !slices.Equal(cfg.Models["both"], []string{"g1"}) {
		t.Error("修改 GetModels 返回的列表影响了配置快照")
	}
}
