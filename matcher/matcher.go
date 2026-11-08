// matcher/matcher.go
package matcher

import (
	"errors"
	"slices"

	"github.com/gjj2828/TinyProxyAPI/config"
	"github.com/gjj2828/TinyProxyAPI/routing"
)

// ErrModelNotConfigured 模型不在 models 表中，且未配置 default platform
var ErrModelNotConfigured = errors.New("model not configured")

type Matcher struct {
	cfg *config.Config
}

func NewMatcher(cfg *config.Config) *Matcher {
	return &Matcher{cfg: cfg}
}

// Route 是一次路由解析的结果：候选列表、候选来源与配置修订号。
// handler 凭这三者驱动轮询注册表；候选平台是否存在不在此处校验，
// 留给 handler 在鉴权之后处理（未知平台本地 404，不消耗任何配额）。
type Route struct {
	PlatformIDs []string
	Source      routing.Source
	Revision    uint64
}

// Match 根据协议和模型名解析平台候选列表，只返回候选列表、来源与 cfg.Revision，
// 不校验候选 platform 是否存在。
// 查找优先级：[models.<protocol>] 专用映射 > [models] 通用映射 > default platform。
// 若既不匹配且未配置 default platform，返回 ErrModelNotConfigured。
func (m *Matcher) Match(protocol, model string) (Route, error) {
	if ids, ok := m.cfg.ModelsByProtocol[protocol][model]; ok {
		return Route{PlatformIDs: ids, Source: routing.SourceProtocol, Revision: m.cfg.Revision}, nil
	}
	if ids, ok := m.cfg.Models[model]; ok {
		return Route{PlatformIDs: ids, Source: routing.SourceGeneric, Revision: m.cfg.Revision}, nil
	}
	if m.cfg.Default.Platform == "" {
		return Route{}, ErrModelNotConfigured
	}
	// 默认平台：候选只有一个，轮询注册表对其直接返回且不创建轮询状态。
	return Route{PlatformIDs: []string{m.cfg.Default.Platform}, Source: routing.SourceDefault, Revision: m.cfg.Revision}, nil
}

// Platform 按 ID 取平台配置副本并填充 ID 字段。
// 返回副本而非共享引用：并发请求各自拿到独立的可变状态，
// 填充 ID 不会回写进共享的 cfg.Platforms（测试等场景手工构造配置
// 绕过 LoadConfig，由 matcher 统一填充，保证所有平台拥有独立的 ID）。
func (m *Matcher) Platform(platformID string) (config.Platform, bool) {
	platform, ok := m.cfg.Platforms[platformID]
	if !ok {
		return config.Platform{}, false
	}
	platform.ID = platformID
	return platform, true
}

// GetAllowedKeys 返回全局 API Key 白名单
func (m *Matcher) GetAllowedKeys() []string {
	return m.cfg.AllowedKeys
}

// GetModels 返回所有配置的模型映射 (modelID -> 平台候选列表)。
// 合并 [models] 通用映射与所有 [models.<protocol>] 协议覆盖；
// 同一模型同时出现在两处时以通用映射为准，避免 /v1/models 出现重复项。
// 返回切片副本，调用方修改结果不会影响配置快照。
func (m *Matcher) GetModels() map[string][]string {
	merged := make(map[string][]string, len(m.cfg.Models))
	for model, ids := range m.cfg.Models {
		merged[model] = slices.Clone(ids)
	}
	for _, byProtocol := range m.cfg.ModelsByProtocol {
		for model, ids := range byProtocol {
			if _, exists := merged[model]; !exists {
				merged[model] = slices.Clone(ids)
			}
		}
	}
	return merged
}
