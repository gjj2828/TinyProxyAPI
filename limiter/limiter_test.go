package limiter

import (
	"context"
	"errors"
	"testing"
	"time"
)

func TestLimiter_FastPathWithinLimit(t *testing.T) {
	// 窗口取得足够大：这个用例不依赖窗口时长，避免调度抖动导致首条记录被 prune 而 flaky。
	l := NewLimiter(500*time.Millisecond, 3)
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
	// 第三次申请是等满一个窗口之后才被放行的：最早的一次放行早已滑出窗口，
	// 窗口内只剩刚放行的这一次，因此窗口计数落在 1~2 之间，
	// 并且任何时刻都不会超过 limit=2（这正是严格滚动窗口的约束）。
	if got := l.WindowCount(); got < 1 || got > 2 {
		t.Errorf("窗口计数应在 1~2 之间（不超过 limit=2），实际 %d", got)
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
		if !errors.Is(err, context.Canceled) {
			t.Errorf("取消后 Acquire 应返回 context.Canceled，实际 %v", err)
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

func TestLimiter_NoLimitPassesThrough(t *testing.T) {
	// rpm <= 0 表示不限流：不记录任何时间戳，直接放行。
	l := NewLimiter(50*time.Millisecond, 0)
	for i := 0; i < 5; i++ {
		res, err := l.Acquire(context.Background())
		if err != nil {
			t.Fatalf("第 %d 次申请失败: %v", i+1, err)
		}
		if res.Waited {
			t.Errorf("第 %d 次申请不应排队（不限流）", i+1)
		}
	}
	if got := l.WindowCount(); got != 0 {
		t.Errorf("不限流时不应记录时间戳，窗口计数应为 0，实际 %d", got)
	}
}

func TestLimiter_RejectsAlreadyCancelledContext(t *testing.T) {
	// 已经取消的 ctx（客户端已断连）必须直接返回错误：
	// 这样的请求不会打到上游，不能占用一次 RPM 额度。
	for _, tc := range []struct {
		name string
		rpm  int
	}{
		{"限流", 2},
		{"不限流", 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			l := NewLimiter(500*time.Millisecond, tc.rpm)
			ctx, cancel := context.WithCancel(context.Background())
			cancel()
			res, err := l.Acquire(ctx)
			if !errors.Is(err, context.Canceled) {
				t.Fatalf("已取消的 ctx 应返回 context.Canceled，实际 %v", err)
			}
			if res.Waited {
				t.Error("已取消的请求不应报告排队")
			}
			if got := l.WindowCount(); got != 0 {
				t.Errorf("已取消的请求不应占用配额，窗口计数应为 0，实际 %d", got)
			}
		})
	}
}

func TestLimiter_ReleaseWinsOverConcurrentCancel(t *testing.T) {
	const window = 40 * time.Millisecond
	l := NewLimiter(window, 1)
	if _, err := l.Acquire(context.Background()); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	type outcome struct {
		res Result
		err error
	}
	ch := make(chan outcome, 1)
	go func() {
		res, err := l.Acquire(ctx)
		ch <- outcome{res: res, err: err}
	}()
	waitFor(t, func() bool { return l.QueueLen() == 1 })
	// 等到窗口滑出、等待者被放行的瞬间立刻取消，制造「放行与取消同时发生」。
	waitFor(t, func() bool { return l.QueueLen() == 0 && l.WindowCount() == 1 })
	cancel()
	var out outcome
	select {
	case out = <-ch:
	case <-time.After(2 * time.Second):
		t.Fatal("等待者未返回")
	}
	// 规范要求：放行与取消几乎同时发生时以「已放行」为准。
	// 等待者已被放行（w.released 为真），因此即便 ctx 同时被取消，也应返回 nil 错误。
	if out.err != nil {
		t.Fatalf("已放行的等待者不应返回错误，实际 %v", out.err)
	}
	if !out.res.Waited {
		t.Error("已放行的等待者应报告发生过排队")
	}
	if got := l.WindowCount(); got != 1 {
		t.Errorf("放行应占用一次额度，窗口计数应为 1，实际 %d", got)
	}
	if got := l.QueueLen(); got != 0 {
		t.Errorf("放行后队列应为空，实际 %d", got)
	}
}

func TestLimiter_InvalidWindowFallsBackToDefault(t *testing.T) {
	// window <= 0 时使用 DefaultWindow。
	for _, w := range []time.Duration{0, -time.Second} {
		l := NewLimiter(w, 1)
		if l.window != DefaultWindow {
			t.Errorf("window=%v 应回落到 DefaultWindow(%v)，实际 %v", w, DefaultWindow, l.window)
		}
	}
}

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
	// 窗口取得足够大（5s）：这个用例关心的是「上限语义」而不是排队时长，
	// 窗口放大后窗口计数不会因为时间流逝而减少，断言不会因机器负载而 flaky。
	r := NewRegistry(5 * time.Second)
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
	assertQueued(t, r, "p", 5)
}

func TestRegistry_SetLimitsPreservesHistoryAndUnlistedPlatforms(t *testing.T) {
	// 窗口取得足够大：这个用例断言的是窗口历史是否被清空，与窗口时长无关。
	r := NewRegistry(5 * time.Second)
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

func TestRegistry_SetLimitsKeepsUnlistedPlatformLimit(t *testing.T) {
	// 窗口足够大，断言不依赖排队时长。
	r := NewRegistry(5 * time.Second)
	// p 的上限是 1（首次访问时由传入的 rpm 建立），并且额度已经用掉一次。
	if _, err := r.Acquire(context.Background(), "p", 1); err != nil {
		t.Fatal(err)
	}
	// 一次只包含别的平台的 SetLimits：p 不在其中。
	r.SetLimits(map[string]int{"other": 3})
	// p 必须仍按原上限 1 排队（额度已用尽）。
	// 窗口计数与上限无关，因此只有「是否排队」才能区分上限有没有被改掉。
	assertQueued(t, r, "p", 1)
}

func TestRegistry_SetLimitsLimitAppliesToPrecreatedLimiter(t *testing.T) {
	r := NewRegistry(5 * time.Second)
	// SetLimits 为尚无流量的平台 q 预先创建限流器，上限取 map 里的 5。
	r.SetLimits(map[string]int{"q": 5})
	// 请求路径传入的 rpm=999 不得覆盖这个上限。
	for i := 0; i < 5; i++ {
		res, err := r.Acquire(context.Background(), "q", 999)
		if err != nil {
			t.Fatal(err)
		}
		if res.Waited {
			t.Fatalf("第 %d 次申请不应排队（上限 5）", i+1)
		}
	}
	// 第 6 次必须排队：说明用的是 SetLimits 给的 5，而不是请求路径的 999。
	assertQueued(t, r, "q", 999)
}

func TestRegistry_InvalidWindowFallsBackToDefault(t *testing.T) {
	// window <= 0 时使用 DefaultWindow。
	for _, w := range []time.Duration{0, -1 * time.Second} {
		r := NewRegistry(w)
		if r.window != DefaultWindow {
			t.Errorf("window=%v 应回落到 DefaultWindow(%v)，实际 %v", w, DefaultWindow, r.window)
		}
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

// assertQueued 断言对指定平台的这一次申请会排队（额度已用尽），而不是立刻通过。
//
// 申请放在后台 goroutine 里进行：测试用完后会取消它并等它退出，
// 因此不会留下悬挂的 goroutine，也不会让用例一直等到窗口滑出。
func assertQueued(t *testing.T, r *Registry, platformID string, rpm int) {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	// ch 只用来表示「这次申请已经返回」；这里只关心它是否返回，
	// 不关心返回内容（排队中的申请最终是被取消的）。
	ch := make(chan struct{}, 1)
	go func() {
		r.Acquire(ctx, platformID, rpm)
		ch <- struct{}{}
	}()
	// 两种结果二选一：申请立刻返回（说明上限被改坏了），或者进入等待队列。
	passedThrough := false
	waitFor(t, func() bool {
		select {
		case <-ch:
			passedThrough = true
			return true
		default:
		}
		_, queueLen := r.Stats(platformID)
		return queueLen == 1
	})
	if passedThrough {
		t.Fatalf("平台 %q 的申请应排队（上限已用尽），却立刻通过", platformID)
	}
	// 收尾：取消这次排队申请，把它收干净。
	cancel()
	<-ch
}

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
