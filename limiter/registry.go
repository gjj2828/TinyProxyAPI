package limiter

import (
	"context"
	"sync"
	"time"
)

// Registry 按 platform id 索引限流器。
//
// 它跨配置热重载存活：同一个 platform id 始终复用同一个 Limiter，
// 因此窗口历史不会因为改配置而丢失。上限只能通过 SetLimits 更新，
// 请求路径不回写上限，避免热重载竞态把上限改回旧值。
type Registry struct {
	mu       sync.Mutex
	window   time.Duration
	limiters map[string]*Limiter
}

// NewRegistry 创建注册表。window <= 0 时使用 DefaultWindow。
func NewRegistry(window time.Duration) *Registry {
	if window <= 0 {
		window = DefaultWindow
	}
	return &Registry{
		window:   window,
		limiters: make(map[string]*Limiter),
	}
}

// Acquire 为指定平台申请一个槽位。
//
// 限流器已存在时使用它当前的上限（忽略传入的 rpm）——上限只能由
// SetLimits 更新；限流器不存在时用传入的 rpm 创建。
func (r *Registry) Acquire(ctx context.Context, platformID string, rpm int) (Result, error) {
	l := r.limiterFor(platformID, rpm)
	return l.Acquire(ctx)
}

// limiterFor 取出（不存在则创建）平台对应的限流器。
func (r *Registry) limiterFor(platformID string, rpm int) *Limiter {
	r.mu.Lock()
	defer r.mu.Unlock()
	l, ok := r.limiters[platformID]
	if !ok {
		l = NewLimiter(r.window, rpm)
		r.limiters[platformID] = l
	}
	return l
}

// SetLimits 批量更新各平台的上限。limits 的 key 是 platform id。
// 不在 map 中的平台保持原上限不变（其限流器与窗口历史都保留）。
func (r *Registry) SetLimits(limits map[string]int) {
	r.mu.Lock()
	defer r.mu.Unlock()
	for id, rpm := range limits {
		l, ok := r.limiters[id]
		if !ok {
			l = NewLimiter(r.window, rpm)
			r.limiters[id] = l
			continue
		}
		l.SetLimit(rpm)
	}
}

// Stats 返回指定平台当前的窗口计数与等待队列长度。
// 平台不存在时返回 (0, 0)。
func (r *Registry) Stats(platformID string) (int, int) {
	r.mu.Lock()
	l, ok := r.limiters[platformID]
	r.mu.Unlock()
	if !ok {
		return 0, 0
	}
	return l.WindowCount(), l.QueueLen()
}
