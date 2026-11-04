// Package limiter 实现平台级 RPM 限流：严格滚动窗口 + 内部 FIFO 排队。
package limiter

import (
	"context"
	"sync"
	"time"
)

// DefaultWindow 是滚动窗口的默认长度。
const DefaultWindow = 60 * time.Second

// Result 是一次申请槽位的结果，供调用方决定是否打日志。
type Result struct {
	Waited      bool          // 是否发生过排队等待
	WaitedFor   time.Duration // 排队时长（未排队时为 0）
	WindowCount int           // 放行时窗口内的计数（含本次放行）
	QueueLen    int           // 放行后剩余的等待队列长度
}

// waiter 是一个等待中的请求。
type waiter struct {
	ch         chan struct{} // 放行时关闭
	released   bool          // 是否已被放行（受 Limiter.mu 保护）
	enqueuedAt time.Time
}

// Limiter 是单个平台的严格滚动窗口限流器。
//
// 放行条件：当前时刻往前的 window 长度内，已放行次数 < limit。
// 超额的请求进入 FIFO 队列，等到最旧的一条滑出窗口后再放行。
// limit <= 0 表示不限流。
type Limiter struct {
	mu      sync.Mutex
	window  time.Duration
	limit   int
	hits    []time.Time // 窗口内每次放行的时间戳，升序
	waiters []*waiter
	timer   *time.Timer
}

// NewLimiter 创建一个限流器。window <= 0 时使用 DefaultWindow。
func NewLimiter(window time.Duration, rpm int) *Limiter {
	if window <= 0 {
		window = DefaultWindow
	}
	return &Limiter{window: window, limit: rpm}
}

// Acquire 申请一个槽位。额度充足时立即返回；额度耗尽时排队等待，
// 直到窗口腾出空位或 ctx 被取消。
//
// 若进入时 ctx 已经被取消，一律返回 ctx.Err()，既不占用配额也不放行：
// 这种请求不会再打到上游，不应计入窗口统计。
func (l *Limiter) Acquire(ctx context.Context) (Result, error) {
	l.mu.Lock()
	// 先看 ctx 是否已取消：已取消的请求不会真正发往上游，
	// 不能占用配额（否则等于凭空少发一次 RPM）。
	if err := ctx.Err(); err != nil {
		l.mu.Unlock()
		return Result{}, err
	}
	if l.limit <= 0 {
		// 不限流：不记录任何时间戳，直接放行。
		l.mu.Unlock()
		return Result{}, nil
	}
	now := time.Now()
	l.prune(now)
	if len(l.waiters) == 0 && len(l.hits) < l.limit {
		// 快路径：没有排队者且窗口未满，直接放行。
		l.hits = append(l.hits, now)
		count := len(l.hits)
		l.mu.Unlock()
		return Result{WindowCount: count}, nil
	}
	w := &waiter{ch: make(chan struct{}), enqueuedAt: now}
	l.waiters = append(l.waiters, w)
	l.arm(now)
	l.mu.Unlock()

	select {
	case <-w.ch:
	case <-ctx.Done():
	}

	l.mu.Lock()
	defer l.mu.Unlock()
	if w.released {
		// 已放行（与取消几乎同时发生）：按「已放行」处理，槽位已占用。
		// 先 prune 再取长度，保证 WindowCount 与 WindowCount() 的语义一致。
		l.prune(time.Now())
		return Result{
			Waited:      true,
			WaitedFor:   time.Since(w.enqueuedAt),
			WindowCount: len(l.hits),
			QueueLen:    len(l.waiters),
		}, nil
	}
	// 被取消：从等待队列移除，不占用配额。
	l.removeWaiter(w)
	return Result{Waited: true, WaitedFor: time.Since(w.enqueuedAt)}, ctx.Err()
}

// prune 丢弃窗口之外的时间戳。调用方必须持有锁。
func (l *Limiter) prune(now time.Time) {
	cutoff := now.Add(-l.window)
	i := 0
	for i < len(l.hits) && !l.hits[i].After(cutoff) {
		i++
	}
	if i > 0 {
		l.hits = l.hits[i:]
	}
}

// dispatch 按 FIFO 放行等待者，直到窗口内计数达到上限。
// 调用方必须持有锁。
func (l *Limiter) dispatch(now time.Time) {
	l.prune(now)
	if l.limit <= 0 {
		// 上限被取消：所有等待者立即放行。
		for _, w := range l.waiters {
			w.released = true
			close(w.ch)
		}
		l.waiters = nil
		l.stopTimer()
		return
	}
	for len(l.waiters) > 0 && len(l.hits) < l.limit {
		w := l.waiters[0]
		l.waiters = l.waiters[1:]
		l.hits = append(l.hits, now)
		w.released = true
		close(w.ch)
	}
	if len(l.waiters) > 0 {
		l.arm(now)
	} else {
		l.stopTimer()
	}
}

// arm 把定时器对准「最旧一条放行滑出窗口」的时刻。
// 调用方必须持有锁。
//
// 注意：对已经触发过的 time.AfterFunc 调用 Reset 会再调度一次回调，
// 该回调可能与上一次运行并发发生。这在本实现里是安全的——
// onTimer 与 arm 都在同一把锁下运行，dispatch 会重新 prune，
// 并且只在「len(l.hits) < l.limit」时才放行，因此绝不会超发。
// 但正确性依赖这个不变量：改动 dispatch 时必须保持它。
func (l *Limiter) arm(now time.Time) {
	if len(l.waiters) == 0 || len(l.hits) == 0 {
		l.stopTimer()
		return
	}
	next := l.hits[0].Add(l.window)
	delay := next.Sub(now)
	if delay < time.Millisecond {
		delay = time.Millisecond
	}
	if l.timer == nil {
		l.timer = time.AfterFunc(delay, l.onTimer)
		return
	}
	l.timer.Reset(delay)
}

// stopTimer 停掉定时器。调用方必须持有锁。
func (l *Limiter) stopTimer() {
	if l.timer != nil {
		l.timer.Stop()
	}
}

// onTimer 是定时器回调：到点后重新调度。
func (l *Limiter) onTimer() {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.dispatch(time.Now())
}

// removeWaiter 从等待队列移除一个等待者。调用方必须持有锁。
func (l *Limiter) removeWaiter(target *waiter) {
	for i, w := range l.waiters {
		if w == target {
			l.waiters = append(l.waiters[:i], l.waiters[i+1:]...)
			break
		}
	}
	if len(l.waiters) == 0 {
		l.stopTimer()
	}
}

// SetLimit 就地更新上限，并立即重新调度。
// 上限为 0 表示不再限流，所有等待者立即放行。
// rpm < 0 与 0 同义（同样是不限流），本方法不会因此报错：
// 配置层在加载阶段就会拦掉负值，这里只是把该前提写明，免得被误用。
func (l *Limiter) SetLimit(rpm int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.limit = rpm
	l.dispatch(time.Now())
}

// WindowCount 返回当前窗口内的放行次数。
func (l *Limiter) WindowCount() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.prune(time.Now())
	return len(l.hits)
}

// QueueLen 返回当前等待队列长度。
func (l *Limiter) QueueLen() int {
	l.mu.Lock()
	defer l.mu.Unlock()
	return len(l.waiters)
}
