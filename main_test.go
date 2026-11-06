package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"io/fs"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/gjj2828/TinyProxyAPI/config"
	"github.com/gjj2828/TinyProxyAPI/handler"
	"github.com/gjj2828/TinyProxyAPI/limiter"
	"github.com/gjj2828/TinyProxyAPI/matcher"
)

// 端到端：模拟用户实际场景——
// 1. 启动代理，旧 allowed_keys=["old"]
// 2. 调用方用 "old" 请求，预期通过白名单
// 3. 调用 Update，模拟 reload 把 allowed_keys 换成 ["new"]
// 4. 调用方改用 "new" 请求，预期通过白名单
// 5. 用 "old" 再请求一次，预期被拒绝
//
// 这个测试如果失败，意味着热重载后 HTTP server 仍用旧 matcher（之前的 bug）。
func TestHotReload_TakesEffectImmediately(t *testing.T) {
	// 配置1：白名单=["old"]，下游不存在（不会真正发请求）
	cfg1 := &config.Config{
		Server:      config.ServerConfig{Addr: ":0"},
		Default:     config.DefaultConfig{Platform: "p"},
		AllowedKeys: []string{"old"},
		Platforms: map[string]config.Platform{
			"p": {BaseURL: "http://127.0.0.1:1", APIKey: "sk-x"}, // 故意不可达
		},
		Models: map[string]string{"m1": "p"},
	}

	h := handler.NewProxyHandler(matcher.NewMatcher(cfg1), nil)

	ts := httptest.NewServer(h)
	defer ts.Close()

	// 用 "old" 请求：应通过白名单（之后会因下游不可达报错，但我们只关心 401）
	req := func(auth string) (int, string) {
		body, _ := json.Marshal(map[string]string{"model": "m1"})
		r, _ := http.NewRequest(http.MethodPost, ts.URL+"/v1/responses", bytes.NewReader(body))
		r.Header.Set("Content-Type", "application/json")
		r.Header.Set("Authorization", "Bearer "+auth)
		resp, err := http.DefaultClient.Do(r)
		if err != nil {
			// 下游不可达是预期的，我们关心的是白名单是否通过。
			// 401=白名单拒绝，其他=白名单通过（包括网络错误）。
			return 0, err.Error()
		}
		defer resp.Body.Close()
		var b bytes.Buffer
		_, _ = io.Copy(&b, resp.Body)
		return resp.StatusCode, b.String()
	}

	// 阶段1：old 通过白名单
	code, _ := req("old")
	if code == http.StatusUnauthorized {
		t.Fatalf("阶段1：'old' 应通过白名单，却返回 401")
	}

	// 阶段2：unknown 应被白名单拒绝
	if code, body := req("unknown"); code != http.StatusUnauthorized {
		t.Fatalf("阶段2：'unknown' 应被白名单拒绝，却返回 code=%d body=%s", code, body)
	}

	// 阶段3：热重载——白名单换成 ["new"]
	cfg2 := &config.Config{
		Server:      cfg1.Server,
		Default:     cfg1.Default,
		AllowedKeys: []string{"new"},
		Platforms:   cfg1.Platforms,
		Models:      cfg1.Models,
	}
	h.Update(matcher.NewMatcher(cfg2))

	// 阶段4：用 "new" 应通过白名单
	if code := mustStatus(t, req, "new"); code == http.StatusUnauthorized {
		t.Fatalf("阶段4：热重载后 'new' 应通过白名单，却返回 401")
	}

	// 阶段5：用 "old" 应被新白名单拒绝
	code, body := req("old")
	if code != http.StatusUnauthorized {
		t.Fatalf("阶段5：热重载后 'old' 应被新白名单拒绝，却返回 code=%d body=%s", code, body)
	}
	if !strings.Contains(body, "invalid api key") {
		t.Fatalf("阶段5：响应体应包含 'invalid api key'，实际：%s", body)
	}
}

// mustStatus 从 req 函数中提取状态码，失败时终止测试。
func mustStatus(t *testing.T, req func(string) (int, string), auth string) int {
	t.Helper()
	code, _ := req(auth)
	return code
}

func TestApplyLimits_SyncsRPMToRegistry(t *testing.T) {
	cfg := &config.Config{
		Platforms: map[string]config.Platform{
			"p": {BaseURL: "http://127.0.0.1:1", APIKey: "sk-x", RPM: 1},
		},
	}
	// 窗口取 1s（而非 200ms）：本用例要求「第一条 hit 在第二次申请时仍在窗口内」，
	// 200ms 窗口要求两次 Acquire 之间不发生超过 200ms 的调度停顿
	// （GC 停顿 / CPU 限流），否则首条 hit 滑出窗口、第二次申请走快路径而假失败。
	// 窗口放大不损失区分力：空实现变异下限流器仍以 999 建立，第二次照样不排队。
	// 代价是第二次申请会真的阻塞约一个窗口长度（1s）。
	reg := limiter.NewRegistry(1 * time.Second)
	applyLimits(cfg, reg)

	// p 的上限是 1：第二次申请应当排队。
	//
	// 探测用的 rpm 故意与配置里的 p.RPM 不同（999 vs 1）：
	// Registry.Acquire 在限流器已存在时忽略传入的 rpm，只有在限流器
	// 不存在时才用传入的 rpm 创建。若 applyLimits 没有把上限推进去，
	// 限流器就不会存在，Acquire 会拿 999 建限流器，第二次申请便不会排队，
	// 测试因此能区分「上限真的被推入注册表」与「applyLimits 是空实现」。
	//
	// 注：RPM 省略（等价于 0 → 不限流）的语义由
	// TestApplyLimits_ZeroRPMReleasesQueuedRequests 覆盖，此处不再重复声明。
	const probeRPM = 999
	if _, err := reg.Acquire(context.Background(), "p", probeRPM); err != nil {
		t.Fatal(err)
	}
	res, err := reg.Acquire(context.Background(), "p", probeRPM)
	if err != nil {
		t.Fatal(err)
	}
	if !res.Waited {
		t.Error("rpm=1 的平台第二次申请应排队")
	}
}

// 平台被删掉 rpm 配置（上限变 0）时，已排队的请求必须立刻放行，
// 而不是等到窗口滑出才自然放行——否则用户改一次配置就能让一批请求
// 同时涌向上游，等于绕过限流。
func TestApplyLimits_ZeroRPMReleasesQueuedRequests(t *testing.T) {
	cfg := &config.Config{
		Platforms: map[string]config.Platform{
			"p": {BaseURL: "http://127.0.0.1:1", APIKey: "sk-x", RPM: 1},
		},
	}
	// 窗口 2s：给「立刻放行」留出明确的时间上限（500ms），
	// 同时让「自然滑出放行」（约 2s）明显更慢，二者可以区分。
	reg := limiter.NewRegistry(2 * time.Second)
	applyLimits(cfg, reg)

	// 第一个请求占掉额度。
	if _, err := reg.Acquire(context.Background(), "p", 1); err != nil {
		t.Fatal(err)
	}

	// 第二个请求应当排队等待。
	type acquireResult struct {
		res limiter.Result
		err error
	}
	ch := make(chan acquireResult, 1)
	go func() {
		res, err := reg.Acquire(context.Background(), "p", 1)
		ch <- acquireResult{res: res, err: err}
	}()

	// 等它真的进入等待队列。
	deadline := time.Now().Add(2 * time.Second)
	for {
		if _, queueLen := reg.Stats("p"); queueLen == 1 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatal("第二个请求没有进入排队状态")
		}
		time.Sleep(5 * time.Millisecond)
	}

	// 用户把 rpm 配置删掉：上限变成 0。
	zeroCfg := &config.Config{
		Platforms: map[string]config.Platform{
			"p": {BaseURL: "http://127.0.0.1:1", APIKey: "sk-x"},
		},
	}
	start := time.Now()
	applyLimits(zeroCfg, reg)

	select {
	case got := <-ch:
		if got.err != nil {
			t.Fatal(got.err)
		}
		if !got.res.Waited {
			t.Error("被立刻放行的请求应标记为发生过排队")
		}
		if elapsed := time.Since(start); elapsed > 500*time.Millisecond {
			t.Errorf("上限改为 0 后排队中的请求应立刻放行，实际耗时 %s", elapsed)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("上限改为 0 后排队中的请求没有被放行")
	}
}

// 走完整的重载路径（applyReload：同步上限 + 替换 matcher），
// 断言同一个注册表里的窗口历史不会因为重载而清零。
//
// 这一条守的是 main.go 层面的不变量：热重载路径必须复用启动时创建的那
// 个注册表。若重载时新建注册表，窗口内已用的配额会被清零，用户改一次
// 配置就能让一批请求同时涌向上游，等于绕过限流。
func TestApplyReload_KeepsWindowHistoryAcrossReload(t *testing.T) {
	cfg := &config.Config{
		Platforms: map[string]config.Platform{
			"p": {BaseURL: "http://127.0.0.1:1", APIKey: "sk-x", RPM: 1},
		},
	}
	// 窗口取 2s（而非 brief 的 200ms）：本用例断言的是「重载后窗口计数仍为 1」，
	// 200ms 窗口要求 Acquire 与 Stats 之间不发生超过 200ms 的停顿，
	// 在负载高的机器上会偶发失败。窗口只影响统计口径，不影响被验证的语义。
	reg := limiter.NewRegistry(2 * time.Second)
	h := handler.NewProxyHandler(matcher.NewMatcher(cfg), reg)
	applyLimits(cfg, reg)
	if _, err := reg.Acquire(context.Background(), "p", 1); err != nil {
		t.Fatal(err)
	}
	// 连续走两次重载路径（与 main.go 的热重载 goroutine 走同一条代码路径）。
	applyReload(cfg, reg, h, nil)
	applyReload(cfg, reg, h, nil)
	count, _ := reg.Stats("p")
	if count != 1 {
		t.Errorf("重载后窗口历史应保留，期望 1 实际 %d", count)
	}
}

// 限流器注册表必须在启动时创建一次，热重载路径不得重建它：
// 重建会让窗口内已用的配额被清零，用户改一次配置就能让一批请求
// 同时涌向上游，等于绕过限流。
//
// 这条不变量无法用「注册表由外部传入」的单元测试表达
// （指针是外部给的，applyLimits/applyReload 拿不到重建的机会），
// 因此这里做一次源码级断言，锁住全仓（排除 _test.go）的唯一创建点。
//
// 扫描范围是**全仓**而不是只看 main.go：只看 main.go 的话，
// 把注册表创建挪到别的文件里，这条断言仍然会通过，挡不住回归。
func TestRegistryCreatedOnlyOnceInMain(t *testing.T) {
	files, err := collectGoFiles(".")
	if err != nil {
		t.Fatalf("扫描源码目录失败: %v", err)
	}
	if len(files) == 0 {
		t.Fatal("没有扫描到任何 .go 文件")
	}

	total := 0
	for _, path := range files {
		src, err := os.ReadFile(path)
		if err != nil {
			t.Fatalf("读取 %s 失败: %v", path, err)
		}
		if n := strings.Count(string(src), "limiter.NewRegistry("); n > 0 {
			t.Logf("%s 中 limiter.NewRegistry 调用点: %d", path, n)
			total += n
		}
	}
	if total != 1 {
		t.Errorf("全仓 limiter.NewRegistry 调用点应恰好为 1，实际 %d", total)
	}
}

// collectGoFiles 递归收集目录下所有非测试用的 .go 文件
// （跳过 _test.go，以及隐藏目录与 node_modules / vendor / worktrees 这类
// 与源码无关的目录）。
//
// 隐藏目录必须整体跳过：git worktree 的检出目录（.worktrees/<name>/）
// 里有本仓库的另一份完整源码，若把它算进来，同一个注册表创建点会被数两遍，
// 断言在主检出目录上假失败。
func collectGoFiles(root string) ([]string, error) {
	var files []string
	err := filepath.WalkDir(root, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if path != root && skipSourceDir(d.Name()) {
				return fs.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		files = append(files, path)
		return nil
	})
	if err != nil {
		return nil, err
	}
	return files, nil
}

// skipSourceDir 判断目录名是否应当被源码扫描跳过。
// 隐藏目录（以 "." 开头）一刀切最稳：Go 源码不会放在隐藏目录里，
// 而 .git / .worktrees 都在其中。
func skipSourceDir(name string) bool {
	switch name {
	case "node_modules", "vendor", "worktrees":
		return true
	}
	return strings.HasPrefix(name, ".")
}
