# 平台级 RPM 限流与内部排队 实施计划

> **For agentic workers:** REQUIRED SUB-SKILL: Use subagent-driven-development (recommended) or executing-plans to implement this plan task-by-task. Steps use checkbox (`- [ ]`) syntax for tracking.

**Goal:** 给 platform 增加可选的 `rpm` 配置；配置后该平台的所有请求共享一个严格滚动 60 秒窗口配额，超出的请求在代理内部 FIFO 排队等待，直到窗口腾出空位才发往上游，全程不返回 429。

**Architecture:** 新增独立包 `limiter`，内含单平台滚动窗口限流器 `Limiter`（窗口长度可注入，队列内按 FIFO 放行）与按 platform id 索引的 `Registry`（跨配置热重载存活，只更新上限、不清空窗口历史）。handler 在鉴权通过、拿到 platform 之后、构造 `ReverseProxy` 之前向 `Registry` 申请槽位；`matcher.Match` 负责把 platform id 填进 `config.Platform.ID`，让 handler 能定位到对应限流器。main 在启动与每次热重载成功后显式 `SetLimits` 推送上限，请求路径永不回写上限。

**Tech Stack:** Go 1.26.5（module `github.com/gjj2828/TinyProxyAPI`）、标准库 `context`/`sync`/`time`/`log`、`github.com/pelletier/go-toml/v2`（仅用于已有配置解析）。不引入任何新依赖。

**Spec:** `docs/superpowers/specs/2026-11-04-platform-rpm-limit-design.md`

## Global Constraints

- 模块路径 `github.com/gjj2828/TinyProxyAPI`；Go 版本 `go 1.26.5`（见 `go.mod`）。
- **不新增任何第三方依赖**；限流器只用标准库。
- 源码注释、文档注释用**简体中文**；commit message 用**英文 Conventional Commits**（`feat` / `fix` / `docs` / `chore`）。
- `rpm` 缺省或为 `0` = **不限流**，行为与现状完全一致；`rpm < 0` = **配置加载错误**（`LoadConfig` 直接返回 error）。
- 限流口径是**严格滚动窗口**：任意滚动 60 秒窗口内放行次数 ≤ rpm。**不用令牌桶**（令牌桶允许突发，会真的触发上游 429）。
- 排队请求**一直等**，没有超时、没有排队上限、**绝不返回 429**；客户端在等待期间断开则从队列撤出、不占配额。
- 只统计**真正放行到上游**的请求：本地 401/404/400 不计入；上游 4xx/5xx 计入；排队期间取消不计入。
- 上限**只能**由重载方通过 `Registry.SetLimits` 单向更新；请求路径永不回写上限（消除热重载回退竞态）。
- 热重载**不重建** `Registry`、**不清空**窗口历史（清零会让改配置瞬间向上游倾泻请求）。
- `config.Platform.ID` 必须带 `toml:"-"`，否则 go-toml 会把平台表里的 `id` key 当配置解析。
- `README.md` 与 `README_EN.md` 必须同步更新。
- 现有测试全部保持通过（未配置 `rpm` 的平台行为不变）。

## Review Focus

以下 5 条是 spec 隐含、但任何任务的测试都可能漏掉、且一旦出错就会让用户实际受损的边界。每条都已在下方对应任务中落成具体测试。

1. **上限被删除/改为 0 时，已排队的请求必须立刻被放行** —— 否则用户把 `rpm` 删掉后，队列里的请求会永久卡死，上游再也收不到流量。→ Task 2，`TestLimiter_SetLimitZeroReleasesWaiters`
2. **客户端在排队期间断开连接时，不得占用配额** —— 否则一次客户端超时就会白白消耗掉上游的 RPM 配额。→ Task 1，`TestLimiter_CancelDoesNotConsumeQuota`；Task 5，`TestProxyHandler_ClientDisconnectWhileQueued`
3. **把上限调小后，已排队的请求按新上限放行（不得按旧上限多放行）** —— 否则「调小上限保护上游」这个最常见的运维动作完全失效。→ Task 2，`TestLimiter_SetLimitLowerKeepsWaitersQueued`
4. **同一平台的多个模型、多套客户端 api_key 共享同一个配额** —— 用户看到的是「一个上游 api_key 一份配额」，按模型分别计数就会直接打爆上游。→ Task 5，`TestProxyHandler_SharedQuotaAcrossModels`
5. **本地鉴权失败（401）不消耗配额** —— 客户端拿错 key 重试是常态，若 401 也计入，用户会被自己的错误请求卡住。→ Task 5，`TestProxyHandler_LocalAuthFailureDoesNotConsumeQuota`

---

### Task 1: 限流器核心（单平台严格滚动窗口）

**Files:**
- Create: `limiter/limiter.go`
- Test: `limiter/limiter_test.go`

**Interfaces:**
- Consumes: 无（这是第一个任务）。
- Produces:
  ```go
  package limiter

  const DefaultWindow = 60 * time.Second

  // Result 是一次申请槽位的结果。
  type Result struct {
      Waited      bool          // 是否发生过排队等待
      WaitedFor   time.Duration // 排队时长（未排队时为 0）
      WindowCount int           // 放行时窗口内的计数（含本次放行）
      QueueLen    int           // 放行后剩余的等待队列长度
  }

  // Limiter 是单个平台的严格滚动窗口限流器。
  type Limiter struct { /* 未导出字段 */ }

  func NewLimiter(window time.Duration, rpm int) *Limiter
  func (l *Limiter) Acquire(ctx context.Context) (Result, error)
  func (l *Limiter) WindowCount() int
  func (l *Limiter) QueueLen() int
  ```
  - `NewLimiter(window, rpm)`：`window <= 0` 时使用 `DefaultWindow`；`rpm <= 0` 表示不限流。
  - `Acquire` 在 `ctx` 被取消时返回 `ctx.Err()`（即 `context.Canceled`）；其余情况返回 `nil` error。

- [ ] **Step 1: 写失败测试（窗口计数 + 快路径 + 取消）**

在 `limiter/limiter_test.go` 新建 `package limiter`，写入：

```go
func TestLimiter_FastPathWithinLimit(t *testing.T) {
	l := NewLimiter(50*time.Millisecond, 3)
	for i := 0; i < 3; i++ {
		res, err := l.Acquire(context.Background())
		if err != nil {
			t.Fatalf("第 %d 次申请失败: %v", i+1, err)
		}
		if res.Waited {
			t.Errorf("第 %d 次申请不应排队（limit=3）", i+1)
		}
	}
	if got := l.WindowCount(); got != 3 {
		t.Errorf("窗口计数应为 3，实际 %d", got)
	}
}

func TestLimiter_BlocksBeyondLimit(t *testing.T) {
	const window = 60 * time.Millisecond
	l := NewLimiter(window, 2)
	for i := 0; i < 2; i++ {
		if _, err := l.Acquire(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	start := time.Now()
	res, err := l.Acquire(context.Background())
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("第 3 次申请失败: %v", err)
	}
	if !res.Waited {
		t.Error("第 3 次申请应发生排队")
	}
	if elapsed < window*8/10 {
		t.Errorf("第 3 次申请应至少等待 %v，实际只等了 %v", window, elapsed)
	}
	if got := l.WindowCount(); got != 2 {
		t.Errorf("窗口计数应为 2，实际 %d", got)
	}
}

func TestLimiter_CancelDoesNotConsumeQuota(t *testing.T) {
	l := NewLimiter(200*time.Millisecond, 1)
	if _, err := l.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	errCh := make(chan error, 1)
	go func() {
		_, err := l.Acquire(ctx)
		errCh <- err
	}()
	waitFor(t, func() bool { return l.QueueLen() == 1 })
	cancel()
	select {
	case err := <-errCh:
		if err == nil {
			t.Error("取消后 Acquire 应返回错误")
		}
	case <-time.After(time.Second):
		t.Fatal("取消后 Acquire 未返回")
	}
	if got := l.WindowCount(); got != 1 {
		t.Errorf("取消不应占用配额，窗口计数应为 1，实际 %d", got)
	}
	if got := l.QueueLen(); got != 0 {
		t.Errorf("取消后队列应清空，实际 %d", got)
	}
}
```

同时在同文件定义测试辅助函数（供后续任务复用，放在 `limiter/limiter_test.go` 底部）：

```go
// waitFor 轮询直到 cond 为真，超时则测试失败。
func waitFor(t *testing.T, cond func() bool) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if cond() {
			return
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("等待条件超时")
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./limiter/ -run 'TestLimiter_(FastPathWithinLimit|BlocksBeyondLimit|CancelDoesNotConsumeQuota)' -v`

Expected: FAIL —— 编译错误 `undefined: NewLimiter` / `undefined: l.Acquire`（包还不存在）。

- [ ] **Step 3: 实现 `limiter/limiter.go`**

新建文件，写入下列实现（严格按此算法，注释用中文）：

```go
// limiter/limiter.go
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
	Waited      bool
	WaitedFor   time.Duration
	WindowCount int
	QueueLen    int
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
func (l *Limiter) Acquire(ctx context.Context) (Result, error) {
	l.mu.Lock()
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
```

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./limiter/ -v`

Expected: PASS —— 三个测试全部通过。

- [ ] **Step 5: 补充 FIFO 与成批放行的测试**

在 `limiter/limiter_test.go` 追加：

```go
func TestLimiter_ReleasesWaitersInFIFOOrder(t *testing.T) {
	const window = 60 * time.Millisecond
	l := NewLimiter(window, 1)
	if _, err := l.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	order := make(chan int, 3)
	for i := 1; i <= 3; i++ {
		go func(idx int) {
			if _, err := l.Acquire(context.Background()); err != nil {
				t.Errorf("等待者 %d 失败: %v", idx, err)
			}
			order <- idx
		}(i)
		// 等当前这一个确实进入队列，再放下一个，保证入队顺序确定。
		waitFor(t, func() bool { return l.QueueLen() == i })
	}
	for want := 1; want <= 3; want++ {
		select {
		case got := <-order:
			if got != want {
				t.Errorf("放行顺序应为 FIFO，期望 %d 实际 %d", want, got)
			}
		case <-time.After(3 * time.Second):
			t.Fatalf("等待者 %d 未被放行", want)
		}
	}
}

func TestLimiter_ReleasesBurstAtWindowBoundary(t *testing.T) {
	const window = 80 * time.Millisecond
	l := NewLimiter(window, 3)
	start := time.Now()
	for i := 0; i < 3; i++ {
		if _, err := l.Acquire(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	releases := make(chan time.Time, 2)
	for i := 0; i < 2; i++ {
		go func() {
			if _, err := l.Acquire(context.Background()); err != nil {
				t.Errorf("等待失败: %v", err)
			}
			releases <- time.Now()
		}()
	}
	first := <-releases
	second := <-releases
	if first.Sub(start) < window*8/10 {
		t.Errorf("超额请求应等到窗口滑出，实际等了 %v", first.Sub(start))
	}
	if diff := second.Sub(first); diff > 20*time.Millisecond {
		t.Errorf("窗口边界的请求应成批放行，两者相差 %v", diff)
	}
}
```

- [ ] **Step 6: 运行全部 limiter 测试**

Run: `go test ./limiter/ -v -count=1`

Expected: PASS —— 5 个测试全部通过。

- [ ] **Step 7: 提交**

```bash
git add limiter/limiter.go limiter/limiter_test.go
git commit -m "feat: add rolling-window rate limiter"
```

---

### Task 2: 限流器注册表与上限热更新

**Files:**
- Create: `limiter/registry.go`
- Modify: `limiter/limiter.go`（补 `SetLimit` 方法）
- Test: `limiter/limiter_test.go`（追加）

**Interfaces:**
- Consumes: Task 1 的 `Limiter`、`Result`、`NewLimiter`、`DefaultWindow`。
- Produces:
  ```go
  // Registry 按 platform id 索引限流器，跨配置热重载存活。
  type Registry struct { /* 未导出字段 */ }

  func NewRegistry(window time.Duration) *Registry
  func (r *Registry) Acquire(ctx context.Context, platformID string, rpm int) (Result, error)
  func (r *Registry) SetLimits(limits map[string]int)
  func (r *Registry) Stats(platformID string) (windowCount int, queueLen int)
  ```
  - `NewRegistry(window)`：`window <= 0` 时使用 `DefaultWindow`。
  - `Registry.Acquire`：**限流器已存在时使用它当前的上限，忽略传入的 `rpm`**（请求路径不得回写上限）；不存在时用传入的 `rpm` 创建。
  - `Registry.SetLimits(limits)`：map 的 key 是 platform id，value 是新的 rpm。**不在 map 中的平台保持原上限不变**。
  - `Limiter.SetLimit(rpm int)`：就地更新上限，并立即重新调度（上限为 0 时立刻放行全部等待者；上限变大时立刻多放行；上限变小时等待者继续等）。

- [ ] **Step 1: 写失败测试**

在 `limiter/limiter_test.go` 追加：

```go
func TestLimiter_SetLimitZeroReleasesWaiters(t *testing.T) {
	l := NewLimiter(500*time.Millisecond, 1)
	if _, err := l.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := l.Acquire(context.Background()); err != nil {
			t.Errorf("等待者失败: %v", err)
		}
	}()
	waitFor(t, func() bool { return l.QueueLen() == 1 })
	l.SetLimit(0)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("上限置 0 后等待者应立刻被放行")
	}
}

func TestLimiter_SetLimitLowerKeepsWaitersQueued(t *testing.T) {
	const window = 200 * time.Millisecond
	l := NewLimiter(window, 3)
	for i := 0; i < 3; i++ {
		if _, err := l.Acquire(context.Background()); err != nil {
			t.Fatal(err)
		}
	}
	done := make(chan error, 1)
	go func() {
		_, err := l.Acquire(context.Background())
		done <- err
	}()
	waitFor(t, func() bool { return l.QueueLen() == 1 })
	l.SetLimit(1)
	select {
	case err := <-done:
		t.Fatalf("上限调小后等待者不应立刻被放行（err=%v）", err)
	case <-time.After(50 * time.Millisecond):
	}
	if got := l.WindowCount(); got != 3 {
		t.Errorf("窗口历史应保留，期望 3 实际 %d", got)
	}
	// 收尾：等窗口滑出后等待者会被放行，把 goroutine 收干净，
	// 避免测试已经结束后它再往 t 上写日志。
	select {
	case <-done:
	case <-time.After(3 * time.Second):
		t.Fatal("等待者最终应被放行")
	}
}

func TestLimiter_SetLimitHigherReleasesImmediately(t *testing.T) {
	l := NewLimiter(5*time.Second, 1)
	if _, err := l.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	done := make(chan struct{})
	go func() {
		defer close(done)
		if _, err := l.Acquire(context.Background()); err != nil {
			t.Errorf("等待者失败: %v", err)
		}
	}()
	waitFor(t, func() bool { return l.QueueLen() == 1 })
	l.SetLimit(2)
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("上限调大后等待者应立刻被放行")
	}
}

func TestRegistry_ReusesLimiterAndIgnoresIncomingRPM(t *testing.T) {
	r := NewRegistry(200 * time.Millisecond)
	// 首次访问：限流器不存在，用传入的 rpm=5 创建。
	if _, err := r.Acquire(context.Background(), "p", 5); err != nil {
		t.Fatal(err)
	}
	// 上限改成 2。
	r.SetLimits(map[string]int{"p": 2})
	// 第 2 次申请：窗口计数 1 < 2，立即通过。
	res, err := r.Acquire(context.Background(), "p", 5)
	if err != nil {
		t.Fatal(err)
	}
	if res.Waited {
		t.Error("第 2 次申请不应排队")
	}
	count, _ := r.Stats("p")
	if count != 2 {
		t.Errorf("窗口计数应为 2，实际 %d", count)
	}
	// 第 3 次申请：窗口计数已达上限 2，必须排队。
	// 若上限被请求路径传入的 rpm=5 改回，这里就不会排队。
	res, err = r.Acquire(context.Background(), "p", 5)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Waited {
		t.Error("上限为 2 时第 3 次申请应排队，说明上限被请求路径改回了 5")
	}
}

func TestRegistry_SetLimitsPreservesHistoryAndUnlistedPlatforms(t *testing.T) {
	r := NewRegistry(300 * time.Millisecond)
	if _, err := r.Acquire(context.Background(), "p", 1); err != nil {
		t.Fatal(err)
	}
	r.SetLimits(map[string]int{"p": 1, "q": 5})
	count, _ := r.Stats("p")
	if count != 1 {
		t.Errorf("SetLimits 不应清空窗口历史，期望 1 实际 %d", count)
	}
	// "p" 不在这次 SetLimits 之外的情况：换一批 map，"p" 保持原值。
	r.SetLimits(map[string]int{"other": 3})
	count, _ = r.Stats("p")
	if count != 1 {
		t.Errorf("未列出的平台应保持原值，窗口计数期望 1 实际 %d", count)
	}
}

func TestRegistry_ZeroLimitMeansUnlimited(t *testing.T) {
	r := NewRegistry(300 * time.Millisecond)
	if _, err := r.Acquire(context.Background(), "p", 2); err != nil {
		t.Fatal(err)
	}
	r.SetLimits(map[string]int{"p": 0})
	res, err := r.Acquire(context.Background(), "p", 2)
	if err != nil {
		t.Fatal(err)
	}
	if res.Waited {
		t.Error("上限为 0 表示不限流，不应排队")
	}
}

func TestRegistry_PlatformsAreIndependent(t *testing.T) {
	r := NewRegistry(300 * time.Millisecond)
	if _, err := r.Acquire(context.Background(), "p", 1); err != nil {
		t.Fatal(err)
	}
	res, err := r.Acquire(context.Background(), "q", 1)
	if err != nil {
		t.Fatal(err)
	}
	if res.Waited {
		t.Error("不同平台不应互相影响")
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./limiter/ -v -run 'SetLimit|Registry'`

Expected: FAIL —— 编译错误 `undefined: NewRegistry` / `l.SetLimit undefined`。

- [ ] **Step 3: 实现 `Limiter.SetLimit`**

在 `limiter/limiter.go` 的 `WindowCount` 之前追加：

```go
// SetLimit 就地更新上限，并立即重新调度。
// 上限为 0 表示不再限流，所有等待者立即放行。
func (l *Limiter) SetLimit(rpm int) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.limit = rpm
	l.dispatch(time.Now())
}
```

- [ ] **Step 4: 实现 `limiter/registry.go`**

新建文件，写入：

```go
// limiter/registry.go
package limiter

import (
	"context"
	"sync"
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
```

注意：`registry.go` 的 import 需要包含 `time`（`NewRegistry` 用到 `time.Duration`），最终为：

```go
import (
	"context"
	"sync"
	"time"
)
```

- [ ] **Step 5: 运行全部 limiter 测试**

Run: `go test ./limiter/ -v -count=1`

Expected: PASS —— 12 个测试全部通过（Task 1 的 5 个 + 本任务新增的 7 个）。

- [ ] **Step 6: 跑竞态检测**

Run: `go test ./limiter/ -race -count=1`

Expected: PASS，无 data race 报告（限流器是多 goroutine 共享的，必须过 race）。

- [ ] **Step 7: 提交**

```bash
git add limiter/registry.go limiter/limiter.go limiter/limiter_test.go
git commit -m "feat: add limiter registry with hot-reloadable limits"
```

---

### Task 3: 配置支持可选的 rpm

**Files:**
- Modify: `config/loader.go:31-34`（`Platform` 结构体）、`config/loader.go:58-65`（`LoadConfig` 装配处）
- Test: `config/loader_test.go`（追加）

**Interfaces:**
- Consumes: 无。
- Produces:
  ```go
  type Platform struct {
      BaseURL string `toml:"base_url"`
      APIKey  string `toml:"api_key"`
      RPM     int    `toml:"rpm"`
      ID      string `toml:"-"`
  }
  ```
  - `RPM`：0 或缺省 = 不限流；负数 = `LoadConfig` 返回错误。
  - `ID`：运行时字段，**不在 `LoadConfig` 里填充**，由 `matcher.Match` 填充（Task 4）。

- [ ] **Step 1: 写失败测试**

在 `config/loader_test.go` 追加：

```go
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
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./config/ -run 'TestLoadConfig_(PlatformRPM|NegativeRPMFails)' -v`

Expected: FAIL —— `cfg.Platforms["limited"].RPM` 编译错误（`Platform` 无 `RPM` 字段）。

- [ ] **Step 3: 实现配置字段与校验**

修改 `config/loader.go` 的 `Platform` 结构体：

```go
type Platform struct {
	BaseURL string `toml:"base_url"`
	APIKey  string `toml:"api_key"`
	// RPM 是该平台每分钟允许的请求数（严格滚动 60 秒窗口）。
	// 0 或缺省表示不限流；负数是配置错误。
	RPM int `toml:"rpm"`
	// ID 是该平台在 [platforms] 中的 key，由 matcher 填充。
	// 带 toml:"-" 以免 go-toml 把平台表里的 id key 当成配置解析。
	ID string `toml:"-"`
}
```

在 `LoadConfig` 中 `cfg := &Config{...}` 之后、`for key, val := range raw.Models` 之前插入校验：

```go
	// rpm 为负数是配置错误：静默按 0（不限流）处理会让限流形同虚设。
	for id, p := range cfg.Platforms {
		if p.RPM < 0 {
			return nil, fmt.Errorf("config: [platforms].%s.rpm must not be negative, got %d", id, p.RPM)
		}
	}
```

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./config/ -v -count=1`

Expected: PASS —— 原有 2 个测试 + 新增 2 个全部通过。

- [ ] **Step 5: 提交**

```bash
git add config/loader.go config/loader_test.go
git commit -m "feat: support optional rpm setting in platform config"
```

---

### Task 4: matcher 在匹配结果里填充 platform id

**Files:**
- Modify: `matcher/matcher.go:28-41`（`Match`）
- Test: `matcher/matcher_test.go`（追加）

**Interfaces:**
- Consumes: Task 3 的 `config.Platform.ID`。
- Produces: `matcher.Match(protocol, model) (*config.Platform, error)` —— **签名不变**，但返回的 `*config.Platform` 的 `ID` 字段被填为该平台在 `[platforms]` 中的 key。

- [ ] **Step 1: 写失败测试**

在 `matcher/matcher_test.go` 追加：

```go
func TestMatch_FillsPlatformID(t *testing.T) {
	cfg := &config.Config{
		Platforms: map[string]config.Platform{
			"openai": {BaseURL: "https://api.openai.com", APIKey: "sk-x"},
		},
		Models: map[string]string{"gpt-4o": "openai"},
	}
	m := NewMatcher(cfg)

	p, err := m.Match("openai", "gpt-4o")
	if err != nil {
		t.Fatalf("Match 失败: %v", err)
	}
	if p.ID != "openai" {
		t.Errorf("期望 platform ID=openai，实际 %q", p.ID)
	}
}
```

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./matcher/ -run TestMatch_FillsPlatformID -v`

Expected: FAIL —— `p.ID` 实际为空串。

- [ ] **Step 3: 实现填充**

修改 `matcher/matcher.go` 的 `Match`：

```go
	platform, ok := m.cfg.Platforms[platformID]
	if !ok {
		return nil, ErrPlatformNotFound
	}
	// 填充平台 id：handler 需要用它去查限流器。
	// 这里填而不是在 config.LoadConfig 里填，是因为测试等场景会手工构造
	// config.Config 绕过 LoadConfig，由 LoadConfig 填会得到空 id，
	// 导致所有平台共用同一个限流桶。
	platform.ID = platformID
	return &platform, nil
```

- [ ] **Step 4: 运行测试确认通过**

Run: `go test ./matcher/ -v -count=1`

Expected: PASS —— 原有 3 个测试 + 新增 1 个全部通过。

- [ ] **Step 5: 提交**

```bash
git add matcher/matcher.go matcher/matcher_test.go
git commit -m "feat: fill platform id in matcher result"
```

---

### Task 5: handler 接入限流（排队 + 日志 + nil 表示不限流）

**Files:**
- Modify: `handler/proxy.go:40-61`（`ProxyHandler` 与 `NewProxyHandler`）、`handler/proxy.go:131-141`（鉴权之后插入申请槽位）
- Modify: `handler/proxy_test.go`（现有 5 处 `NewProxyHandler(...)` 调用点补 `nil`；追加新测试）

**Interfaces:**
- Consumes: Task 2 的 `limiter.Registry` / `limiter.Result`；Task 3 的 `config.Platform.RPM` / `ID`；Task 4 填充好的 `platform.ID`。
- Produces:
  ```go
  func NewProxyHandler(m *matcher.Matcher, registry *limiter.Registry) *ProxyHandler
  ```
  - `registry` 为 `nil` 时完全不限流（行为与现状一致）。

- [ ] **Step 1: 写失败测试**

在 `handler/proxy_test.go` 追加（文件顶部 import 需要补 `"context"`、`"io"`、`"log"`、`"os"`、`"sort"`、`"sync"`、`"time"`、`"github.com/gjj2828/TinyProxyAPI/limiter"`）：

```go
// newRateLimitedHandler 构造一个带限流注册表的 handler，
// 并返回记录上游到达时刻的通道。两个模型都路由到同一个平台 "up"。
func newRateLimitedHandler(t *testing.T, rpm int, window time.Duration) (*ProxyHandler, chan time.Time) {
	t.Helper()
	arrivals := make(chan time.Time, 16)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrivals <- time.Now()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(upstream.Close)

	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			"up": {BaseURL: upstream.URL, APIKey: "sk-upstream", RPM: rpm},
		},
		Models: map[string]string{"model-a": "up", "model-b": "up"},
	}
	registry := limiter.NewRegistry(window)
	registry.SetLimits(map[string]int{"up": rpm})
	return NewProxyHandler(matcher.NewMatcher(cfg), registry), arrivals
}

func TestProxyHandler_QueuesRequestsBeyondRPM(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)

	const window = 80 * time.Millisecond
	h, arrivals := newRateLimitedHandler(t, 2, window)

	post := func() {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(`{"model":"model-a"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer client-key")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Errorf("期望 200，实际 %d", w.Code)
		}
	}

	var wg sync.WaitGroup
	for i := 0; i < 3; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			post()
		}()
	}
	wg.Wait()

	var times []time.Time
	for i := 0; i < 3; i++ {
		select {
		case at := <-arrivals:
			times = append(times, at)
		case <-time.After(3 * time.Second):
			t.Fatalf("上游只收到 %d 个请求，期望 3 个", len(times))
		}
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	if gap := times[2].Sub(times[0]); gap < window*8/10 {
		t.Errorf("第 3 个请求应被延迟至少 %v，实际间隔 %v", window, gap)
	}
}

func TestProxyHandler_SharedQuotaAcrossModels(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)

	const window = 80 * time.Millisecond
	h, arrivals := newRateLimitedHandler(t, 1, window)

	post := func(model string) {
		req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(`{"model":"`+model+`"}`))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer client-key")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
	}

	var wg sync.WaitGroup
	for _, model := range []string{"model-a", "model-b"} {
		wg.Add(1)
		go func(m string) {
			defer wg.Done()
			post(m)
		}(model)
	}
	wg.Wait()

	var times []time.Time
	for i := 0; i < 2; i++ {
		select {
		case at := <-arrivals:
			times = append(times, at)
		case <-time.After(3 * time.Second):
			t.Fatalf("上游只收到 %d 个请求，期望 2 个", len(times))
		}
	}
	sort.Slice(times, func(i, j int) bool { return times[i].Before(times[j]) })
	if gap := times[1].Sub(times[0]); gap < window*8/10 {
		t.Errorf("同一平台的两个模型应共享配额，实际间隔 %v", gap)
	}
}

func TestProxyHandler_TokenCountEndpointConsumesQuota(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)

	const window = 80 * time.Millisecond
	h, arrivals := newRateLimitedHandler(t, 1, window)

	// token 计数端点同样是发往上游的请求，占用配额。
	countReq := httptest.NewRequest(http.MethodPost, "/v1/messages/count_tokens", bytes.NewBufferString(`{"model":"model-a"}`))
	countReq.Header.Set("Content-Type", "application/json")
	countReq.Header.Set("x-api-key", "client-key")
	countResp := httptest.NewRecorder()
	h.ServeHTTP(countResp, countReq)
	if countResp.Code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", countResp.Code)
	}

	start := time.Now()
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(`{"model":"model-a"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", w.Code)
	}
	if elapsed := time.Since(start); elapsed < window*8/10 {
		t.Errorf("token 计数端点应占用配额，后续请求应被延迟，实际只延迟 %v", elapsed)
	}
	for i := 0; i < 2; i++ {
		select {
		case <-arrivals:
		case <-time.After(3 * time.Second):
			t.Fatalf("上游只收到 %d 个请求，期望 2 个", i)
		}
	}
}

func TestProxyHandler_LocalAuthFailureDoesNotConsumeQuota(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)

	const window = 300 * time.Millisecond
	h, arrivals := newRateLimitedHandler(t, 1, window)

	// 第一次请求鉴权失败（401），不应占用配额。
	bad := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(`{"model":"model-a"}`))
	bad.Header.Set("Content-Type", "application/json")
	bad.Header.Set("Authorization", "Bearer wrong-key")
	badResp := httptest.NewRecorder()
	h.ServeHTTP(badResp, bad)
	if badResp.Code != http.StatusUnauthorized {
		t.Fatalf("期望 401，实际 %d", badResp.Code)
	}

	start := time.Now()
	good := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(`{"model":"model-a"}`))
	good.Header.Set("Content-Type", "application/json")
	good.Header.Set("Authorization", "Bearer client-key")
	goodResp := httptest.NewRecorder()
	h.ServeHTTP(goodResp, good)
	elapsed := time.Since(start)

	if goodResp.Code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", goodResp.Code)
	}
	if elapsed > window/2 {
		t.Errorf("鉴权失败的请求不应消耗配额，实际延迟 %v", elapsed)
	}
	select {
	case <-arrivals:
	case <-time.After(time.Second):
		t.Fatal("上游未收到请求")
	}
}

func TestProxyHandler_ClientDisconnectWhileQueued(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)

	const window = 300 * time.Millisecond
	h, arrivals := newRateLimitedHandler(t, 1, window)

	// 第一个请求占用配额。
	first := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(`{"model":"model-a"}`))
	first.Header.Set("Content-Type", "application/json")
	first.Header.Set("Authorization", "Bearer client-key")
	firstResp := httptest.NewRecorder()
	h.ServeHTTP(firstResp, first)

	// 第二个请求排队期间客户端断开。
	ctx, cancel := context.WithCancel(context.Background())
	second := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(`{"model":"model-a"}`)).WithContext(ctx)
	second.Header.Set("Content-Type", "application/json")
	second.Header.Set("Authorization", "Bearer client-key")
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(httptest.NewRecorder(), second)
	}()

	waitForQueue(t, h)
	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("客户端断开后 handler 应立即结束")
	}

	// 断开的请求不应打到上游
	time.Sleep(100 * time.Millisecond)
	select {
	case at := <-arrivals:
		t.Errorf("断开的请求不应发往上游，但收到了到达记录 %v", at)
	default:
	}
}
```

同时追加一个辅助函数（放在 `handler/proxy_test.go` 底部）：

```go
// waitForQueue 等待 handler 内部出现排队（通过注册表的队列长度观察）。
func waitForQueue(t *testing.T, h *ProxyHandler) {
	t.Helper()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if h.limiters != nil {
			if _, q := h.limiters.Stats("up"); q > 0 {
				return
			}
		}
		time.Sleep(time.Millisecond)
	}
	t.Fatal("等待排队超时")
}
```

该辅助函数依赖 `ProxyHandler` 暴露 `limiters` 字段（同包测试可以直接访问未导出字段）。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test ./handler/ -run 'TestProxyHandler_(Queues|SharedQuota|LocalAuthFailure|ClientDisconnect)' -v`

Expected: FAIL —— 编译错误 `NewProxyHandler` 参数不匹配 / `h.limiters` 未定义 / `limiter` 包未导入。

- [ ] **Step 3: 修改 `ProxyHandler` 与构造函数**

修改 `handler/proxy.go`：

```go
import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httputil"
	"net/url"
	"strings"
	"sync/atomic"

	"github.com/gjj2828/TinyProxyAPI/limiter"
	"github.com/gjj2828/TinyProxyAPI/matcher"
)

// ProxyHandler 是 HTTP server 持有的单例 handler。
// matcher 通过 atomic.Pointer 持有，支持运行时原子替换（热重载）。
// limiters 是平台级限流器注册表，为 nil 时完全不限流。
type ProxyHandler struct {
	matcher  atomic.Pointer[matcher.Matcher]
	limiters *limiter.Registry
}

// NewProxyHandler 创建 handler。registry 为 nil 时不做任何限流。
func NewProxyHandler(m *matcher.Matcher, registry *limiter.Registry) *ProxyHandler {
	h := &ProxyHandler{limiters: registry}
	h.matcher.Store(m)
	return h
}
```

- [ ] **Step 4: 在鉴权之后插入槽位申请**

在 `handler/proxy.go` 的 `ServeHTTP` 中，鉴权通过之后（`isAllowedKey` 判断之后）、构造 `target` 之前插入：

```go
	// 平台级 RPM 限流：额度耗尽时在代理内部排队，直到窗口腾出空位。
	// 槽位在鉴权与模型匹配之后才申请，因此本地 401/404/400 不消耗配额。
	if h.limiters != nil && platform.RPM > 0 {
		result, err := h.limiters.Acquire(r.Context(), platform.ID, platform.RPM)
		if err != nil {
			// 客户端在排队期间断开，响应已经无处可去，直接结束。
			return
		}
		if result.Waited {
			log.Printf("platform %s rate-limited: waited %s (window count %d, queue %d)",
				platform.ID, result.WaitedFor, result.WindowCount, result.QueueLen)
		}
	}
```

- [ ] **Step 5: 更新现有测试的调用点**

`handler/proxy_test.go` 中 5 处 `NewProxyHandler(...)` 全部补 `nil`：

- 第 28 行：`h := NewProxyHandler(m)` → `h := NewProxyHandler(m, nil)`
- 第 86 行：`h := NewProxyHandler(m)` → `h := NewProxyHandler(m, nil)`
- 第 188 行：`h := NewProxyHandler(matcher.NewMatcher(cfg))` → `h := NewProxyHandler(matcher.NewMatcher(cfg), nil)`
- 第 269 行：同上
- 第 341 行：同上

- [ ] **Step 6: 运行 handler 测试确认通过**

Run: `go test ./handler/ -v -count=1`

Expected: PASS —— 原有 4 个测试 + 新增 5 个全部通过。

- [ ] **Step 7: 提交**

```bash
git add handler/proxy.go handler/proxy_test.go
git commit -m "feat: queue requests exceeding platform rpm limit"
```

---

### Task 6: main 注入注册表并在热重载时同步上限

**Files:**
- Modify: `main.go:233-235`（创建 handler）、`main.go:271-287`（热重载 goroutine）
- Modify: `main_test.go:37`（`NewProxyHandler` 调用点补 `nil`）、追加新测试

**Interfaces:**
- Consumes: Task 2 的 `limiter.NewRegistry` / `Registry.SetLimits`；Task 3 的 `config.Platform.RPM`；Task 5 的 `handler.NewProxyHandler(m, registry)`。
- Produces（main 包内）：
  ```go
  // applyLimits 把配置里的 rpm 同步到限流器注册表。
  func applyLimits(cfg *config.Config, reg *limiter.Registry)
  ```

- [ ] **Step 1: 写失败测试**

在 `main_test.go` 追加：

```go
func TestApplyLimits_SyncsRPMToRegistry(t *testing.T) {
	cfg := &config.Config{
		Platforms: map[string]config.Platform{
			"p": {BaseURL: "http://127.0.0.1:1", APIKey: "sk-x", RPM: 1},
			"q": {BaseURL: "http://127.0.0.1:1", APIKey: "sk-y"},
		},
	}
	reg := limiter.NewRegistry(200 * time.Millisecond)
	applyLimits(cfg, reg)

	// p 的上限是 1：第二次申请应当排队。
	if _, err := reg.Acquire(context.Background(), "p", 1); err != nil {
		t.Fatal(err)
	}
	res, err := reg.Acquire(context.Background(), "p", 1)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Waited {
		t.Error("rpm=1 的平台第二次申请应排队")
	}
}

func TestApplyLimits_KeepsWindowHistoryAcrossReload(t *testing.T) {
	cfg := &config.Config{
		Platforms: map[string]config.Platform{
			"p": {BaseURL: "http://127.0.0.1:1", APIKey: "sk-x", RPM: 1},
		},
	}
	reg := limiter.NewRegistry(200 * time.Millisecond)
	applyLimits(cfg, reg)
	if _, err := reg.Acquire(context.Background(), "p", 1); err != nil {
		t.Fatal(err)
	}
	// 模拟热重载：同一份配置再推一次。
	applyLimits(cfg, reg)
	count, _ := reg.Stats("p")
	if count != 1 {
		t.Errorf("重载后窗口历史应保留，期望 1 实际 %d", count)
	}
}
```

`main_test.go` 的 import 需要补 `"context"`、`"time"`、`"github.com/gjj2828/TinyProxyAPI/limiter"`。

- [ ] **Step 2: 运行测试确认失败**

Run: `go test . -run 'TestApplyLimits' -v`

Expected: FAIL —— 编译错误 `undefined: applyLimits`。

- [ ] **Step 3: 实现 `applyLimits` 并接入 main**

在 `main.go` 的 import 中加入 `"github.com/gjj2828/TinyProxyAPI/limiter"`。

在 `main.go` 中新增函数（放在 `toggleLogWindow` 之前）：

```go
// applyLimits 把配置里的 rpm 同步到限流器注册表。
//
// 上限只在这里更新（重载方单向推送），请求路径不回写上限，
// 这样「重载前读到旧 matcher 的请求」不会把上限改回旧值。
// 不在配置里的平台保持原上限不变，其窗口历史也保留。
func applyLimits(cfg *config.Config, reg *limiter.Registry) {
	limits := make(map[string]int, len(cfg.Platforms))
	for id, p := range cfg.Platforms {
		limits[id] = p.RPM
	}
	reg.SetLimits(limits)
}
```

修改 `main.go` 中创建 handler 的位置：

```go
	// 启动 HTTP 服务器
	m := matcher.NewMatcher(conf)
	// 限流器注册表跨热重载存活：同一个 platform id 始终复用同一个限流器，
	// 因此改配置不会清空已用配额，避免瞬间向上游倾泻一批请求。
	registry := limiter.NewRegistry(limiter.DefaultWindow)
	applyLimits(conf, registry)
	h := handler.NewProxyHandler(m, registry)
```

修改热重载 goroutine（`h.Update(...)` 之前）：

```go
			// 同步各平台的 rpm 上限；注册表本身不重建，窗口历史得以保留。
			applyLimits(newCfg, registry)
			h.Update(matcher.NewMatcher(newCfg))
```

- [ ] **Step 4: 更新 `main_test.go` 里现有的调用点**

`main_test.go` 第 37 行：`h := handler.NewProxyHandler(matcher.NewMatcher(cfg1))` → `h := handler.NewProxyHandler(matcher.NewMatcher(cfg1), nil)`

- [ ] **Step 5: 运行全部测试确认通过**

Run: `go test ./... -count=1`

Expected: PASS —— 所有包测试通过（config / limiter / matcher / handler / main / signal / state / tray）。

- [ ] **Step 6: 跑竞态检测**

Run: `go test ./... -race -count=1`

Expected: PASS，无 data race 报告。

- [ ] **Step 7: 提交**

```bash
git add main.go main_test.go
git commit -m "feat: sync platform rpm limits on startup and config reload"
```

---

### Task 7: 文档（配置模板 + 双语 README）

**Files:**
- Modify: `config.toml.example:15-18`
- Modify: `README.md`（特性列表、`### 配置文件` 段落、新增 `### 平台限流（RPM）` 小节）
- Modify: `README_EN.md`（与 `README.md` 对应的位置）

**Interfaces:**
- Consumes: Task 3 的 `rpm` 配置语义。
- Produces: 无代码接口。

- [ ] **Step 1: 更新 `config.toml.example`**

把 `[platforms]` 段替换为：

```toml
[platforms]
# 可选：rpm = 该平台每分钟允许的请求数（严格滚动 60 秒窗口）。
# 路由到同一平台的所有模型、所有客户端 key 共用这一份配额。
# 超额的请求会在代理内部排队等待，不会返回 429。
# 不写 rpm（或写 0）表示不限流，行为与不配置时完全一致。
"openai"    = { base_url = "https://api.openai.com",    api_key = "sk-your-openai-key", rpm = 60 }
"anthropic" = { base_url = "https://api.anthropic.com", api_key = "sk-ant-your-anthropic-key" }
"relay"     = { base_url = "https://your-relay.example.com", api_key = "sk-your-relay-key" }
```

- [ ] **Step 2: 更新 `README.md`**

在「## 特性」列表中，`- **平台抽象** ...` 那一行之后追加：

```markdown
- **平台限流** - 可选为平台配置 `rpm`（每分钟请求数）；超额的请求在代理内部排队，不会返回 429
```

把「### 配置文件」的代码块里的 `[platforms]` 两行改为：

```toml
[platforms]
"openai" = { base_url = "https://api.openai.com", api_key = "sk-your-key", rpm = 60 }
"anthropic" = { base_url = "https://api.anthropic.com", api_key = "sk-ant-your-key" }
```

并在「### 运行」小节之前（`> ⚠️ **TOML 坑**` 提示块之后）新增小节：

```markdown
### 平台限流（RPM）

给平台加上可选的 `rpm`（每分钟请求数）后，代理会在本地把超额的请求排队，保证**任意滚动 60 秒窗口内发往上游的请求数不超过 `rpm`**——这正是上游账号配额的判定方式，因此不会触发上游 429。

- **平台级配额**：路由到同一平台的所有模型、所有客户端 api_key 共用这一份配额（它们对应的是上游同一个 api_key）。
- **一直等，不拒绝**：超额的请求在代理内部按先进先出排队，直到窗口腾出空位才发往上游。代理不会因为排队而返回 429。
- **不写 `rpm` 就是不限流**：行为与不加这个配置时完全一样，`rpm = 0` 亦然。
- **只统计真正发往上游的请求**：本地鉴权失败（401）、模型未配置（404）、body 解析失败（400）都不占用配额。
- **客户端断开**：等待期间客户端断开连接的请求会退出队列，不占用配额。
- **热重载**：改完 `config.toml` 保存即生效。调整上限不会清空已用配额，因此调小上限不会让请求突然涌向上游。

```toml
[platforms]
# 该平台共享 60 次/分钟的配额，超出的请求在代理内部排队
"openai" = { base_url = "https://api.openai.com", api_key = "sk-your-key", rpm = 60 }
```

> `rpm` 必须是非负整数；写成负数会导致配置加载失败并弹出错误提示。
```

- [ ] **Step 3: 更新 `README_EN.md`（同步英文版）**

在「## Features」列表中，`- **Platform Abstraction** ...` 那一行之后追加：

```markdown
- **Platform Rate Limit** - Optionally set `rpm` (requests per minute) per platform; excess requests queue inside the proxy instead of getting a 429
```

把「### Configuration File」代码块里的 `[platforms]` 两行改为：

```toml
[platforms]
"openai" = { base_url = "https://api.openai.com", api_key = "sk-your-key", rpm = 60 }
"anthropic" = { base_url = "https://api.anthropic.com", api_key = "sk-ant-your-key" }
```

并在「### Running」小节之前（`> ⚠️ **TOML Gotcha**` 提示块之后）新增小节：

```markdown
### Platform Rate Limit (RPM)

Adding an optional `rpm` (requests per minute) to a platform makes the proxy queue excess requests locally, so that **no rolling 60-second window ever sends more than `rpm` requests upstream**—exactly how upstream account quotas are counted, so upstream 429s are avoided.

- **Platform-level quota**: every model routed to the platform and every client API key share the same quota (they all map to the same upstream API key).
- **Wait, never reject**: excess requests queue inside the proxy in FIFO order and are forwarded only once the window frees up. The proxy never returns 429 because of queueing.
- **No `rpm` means unlimited**: behavior is identical to not configuring it; `rpm = 0` is the same.
- **Only requests actually sent upstream count**: local auth failures (401), unconfigured models (404) and malformed bodies (400) never consume quota.
- **Client disconnects**: a request whose client disconnects while waiting leaves the queue without consuming quota.
- **Hot reload**: changes to `config.toml` take effect on save. Adjusting the limit never clears the already-used quota, so lowering it will not suddenly flood the upstream.

```toml
[platforms]
# This platform shares a 60 requests/minute quota; excess requests queue inside the proxy
"openai" = { base_url = "https://api.openai.com", api_key = "sk-your-key", rpm = 60 }
```

> `rpm` must be a non-negative integer; a negative value makes config loading fail with an error dialog.
```

- [ ] **Step 4: 校验文档同步**

Run: `Select-String -Path README.md -Pattern 'rpm'` 与 `Select-String -Path README_EN.md -Pattern 'rpm'`

Expected: 两个文件都命中，且都包含 `rpm = 60`、`Rolling 60`/「滚动 60 秒」与「429」相关说明——确认中英文两版都覆盖了限流语义。

- [ ] **Step 5: 确认示例配置仍能加载**

Run: `go test ./config/ -v -count=1`

Expected: PASS（`config/template_test.go` 会校验 `config.toml.example` 是合法 TOML 且能被解析）。

若 `config/template_test.go` 不校验 example 文件，则手动确认：

Run: `go run ./tools/... `（无对应工具时跳过）——改为在 PowerShell 中执行 `go test ./config/ -count=1` 并人工核对 example 内容。

- [ ] **Step 6: 提交**

```bash
git add config.toml.example README.md README_EN.md
git commit -m "docs: document platform rpm limit and internal queueing"
```

---

## 完成后的验收

- [ ] `go build ./...` 通过。
- [ ] `go test ./... -count=1` 全部通过。
- [ ] `go test ./... -race -count=1` 无竞态。
- [ ] `go vet ./...` 无输出。
- [ ] 手动验证（可选，需真实上游账号）：在 `config.toml` 里给某平台加 `rpm = 5`，并发发起 10 个请求，确认上游全部收到请求、时间被拉开在 60 秒窗口内，且代理不返回 429。
