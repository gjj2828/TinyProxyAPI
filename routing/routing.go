// Package routing 实现跨 reload 的轮询注册表：一个模型名映射到多个上游平台，
// 请求严格按配置顺序轮流选择；轮询位置保存在内存中（不随 reload 丢失），
// 并带 revision 机制保证旧 revision 的迟到在途请求不会污染新状态。
package routing

import (
	"slices"
	"sync"
)

// Source 区分平台候选列表的来源，是轮询键的一部分。
type Source string

const (
	// SourceDefault 是默认平台列表来源：候选只有一个，不需要轮询。
	SourceDefault Source = "default"
	// SourceGeneric 是通用候选列表来源。
	SourceGeneric Source = "generic"
	// SourceProtocol 是协议专用候选列表来源。
	SourceProtocol Source = "protocol"
)

// Key 是轮询键：协议、来源、模型三者组合互不影响。
type Key struct {
	Protocol string
	Source   Source
	Model    string
}

// state 记录某个键的轮询位置。
type state struct {
	list     []string // 该 revision 下的候选列表副本
	next     int      // 下一次要交出的元素索引
	revision uint64   // 最近一次写入该状态的 revision
}

// Registry 是并发安全、跨 reload 持久存在的轮询注册表。
type Registry struct {
	mu     sync.Mutex
	states map[Key]state
}

// NewRegistry 创建一个空的轮询注册表。
func NewRegistry() *Registry {
	return &Registry{states: map[Key]state{}}
}

// Next 按严格轮询顺序为 key 选出一个平台，返回选中的平台 ID。
// 返回的 bool == false 只表示候选列表为空。
//
// 在锁内按 revision 分支：
//   - SourceDefault：直接返回唯一候选，不创建也不修改轮询状态；
//   - 请求 revision 高于状态 revision：新 revision 生效——列表相同则保留
//     下一位置，列表不同则重置为 0，并更新状态 revision；
//   - 请求 revision 低于状态 revision：这是旧 revision 的迟到在途请求——
//     无论传入列表与当前状态是否一致，都返回传入列表的第一个元素，
//     不修改当前状态。旧请求若改写状态，会把新 revision 已推进的位置
//     打回，造成重复或跳号；
//   - 请求 revision 等于状态 revision：列表相同则正常推进，列表不同则
//     防御性重置为 0。
//
// 列表比较用 slices.Equal；状态中的列表与传入列表都使用副本，
// 避免调用方后续修改 platformIDs 影响内存状态。
// 空列表返回 ("", false)，不写状态。
func (r *Registry) Next(key Key, revision uint64, platformIDs []string) (string, bool) {
	r.mu.Lock()
	defer r.mu.Unlock()

	if len(platformIDs) == 0 {
		return "", false
	}

	if key.Source == SourceDefault {
		// 默认来源配置里只有一个候选，直接返回，无需轮询状态
		return platformIDs[0], true
	}

	// 复制候选列表，隔离调用方后续对该切片的修改
	list := slices.Clone(platformIDs)
	cur, exists := r.states[key]

	// 本次要交出的元素索引 pick，写回时 next 推进到 (pick+1)%len
	switch {
	case !exists || revision > cur.revision:
		// 新 revision 生效：列表相同则保留下一位置，列表不同则重置为 0
		pick := 0
		if exists && slices.Equal(cur.list, list) {
			pick = cur.next
		}
		r.states[key] = state{list: list, next: (pick + 1) % len(list), revision: revision}
		return list[pick], true

	case revision < cur.revision:
		// 旧 revision 的迟到在途请求：无论传入列表与当前状态是否一致，
		// 都返回调用方列表的第一个元素，绝不写状态——旧请求改写状态会把
		// 新 revision 已推进的位置打回，造成重复或跳号。
		return list[0], true

	case slices.Equal(cur.list, list):
		// 同 revision 且列表未变：正常推进
		r.states[key] = state{list: cur.list, next: (cur.next + 1) % len(list), revision: cur.revision}
		return list[cur.next], true

	default:
		// 走到这里的只剩「同 revision 但列表变化」（理论上不应发生）：防御性重置为 0
		r.states[key] = state{list: list, next: 1 % len(list), revision: cur.revision}
		return list[0], true
	}
}
