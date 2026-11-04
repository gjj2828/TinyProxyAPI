package limiter

import (
	"context"
	"testing"
	"time"
)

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
