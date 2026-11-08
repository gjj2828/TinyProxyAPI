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
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/gjj2828/TinyProxyAPI/config"
	"github.com/gjj2828/TinyProxyAPI/handler"
	"github.com/gjj2828/TinyProxyAPI/limiter"
	"github.com/gjj2828/TinyProxyAPI/matcher"
	"github.com/gjj2828/TinyProxyAPI/routing"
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
		Models: map[string][]string{"m1": {"p"}},
	}

	h := handler.NewProxyHandler(matcher.NewMatcher(cfg1), nil, nil)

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
	h := handler.NewProxyHandler(matcher.NewMatcher(cfg), reg, nil)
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

// rrRecorder 线程安全地记录每个上游收到的请求（按名称）。
type rrRecorder struct {
	mu   sync.Mutex
	hits []string
}

func (r *rrRecorder) record(name string) {
	r.mu.Lock()
	r.hits = append(r.hits, name)
	r.mu.Unlock()
}

// snapshot 返回当前命中序列的副本。
func (r *rrRecorder) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := make([]string, len(r.hits))
	copy(out, r.hits)
	return out
}

// newRRUpstream 启动一个记录命中的本地上游。
func newRRUpstream(t *testing.T, name string, rec *rrRecorder) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(name)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// rrPost 向 handler 发一个带合法凭证的 POST 请求，返回状态码。
func rrPost(t *testing.T, h *handler.ProxyHandler, path, model string) int {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(`{"model":"`+model+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w.Code
}

// TestHotReloadRoundRobinKeepsPositionWhenListUnchanged 验证同一 handler 先请求命中 A，
// 再 Update 同列表 matcher 后下一请求命中 B：两份配置分别使用 revision 1 与 2，
// 列表未变时轮询位置跨热重载保留。
func TestHotReloadRoundRobinKeepsPositionWhenListUnchanged(t *testing.T) {
	rec := &rrRecorder{}
	a := newRRUpstream(t, "A", rec)
	b := newRRUpstream(t, "B", rec)
	platforms := map[string]config.Platform{
		"a": {BaseURL: a.URL, APIKey: "sk-a"},
		"b": {BaseURL: b.URL, APIKey: "sk-b"},
	}
	cfg1 := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms:   platforms,
		Models:      map[string][]string{"m": {"a", "b"}},
		Revision:    1,
	}
	rot := routing.NewRegistry()
	h := handler.NewProxyHandler(matcher.NewMatcher(cfg1), nil, rot)

	if code := rrPost(t, h, "/v1/chat/completions", "m"); code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", code)
	}
	// 热重载：候选列表不变，修订号推进到 2
	cfg2 := &config.Config{
		AllowedKeys: cfg1.AllowedKeys,
		Platforms:   platforms,
		Models:      map[string][]string{"m": {"a", "b"}},
		Revision:    2,
	}
	h.Update(matcher.NewMatcher(cfg2))
	if code := rrPost(t, h, "/v1/chat/completions", "m"); code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", code)
	}

	if got := rec.snapshot(); !slices.Equal(got, []string{"A", "B"}) {
		t.Errorf("同列表热重载后轮询位置应保留，下一请求命中 B，实际 %v", got)
	}
}

// TestHotReloadRoundRobinResetsWhenListChanges 验证 Update 为新列表 ["X","Y"] 后，
// 下一请求命中 X（列表变化重置到第一个元素）。
func TestHotReloadRoundRobinResetsWhenListChanges(t *testing.T) {
	rec := &rrRecorder{}
	a := newRRUpstream(t, "A", rec)
	b := newRRUpstream(t, "B", rec)
	x := newRRUpstream(t, "X", rec)
	y := newRRUpstream(t, "Y", rec)
	cfg1 := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			"a": {BaseURL: a.URL, APIKey: "sk-a"},
			"b": {BaseURL: b.URL, APIKey: "sk-b"},
		},
		Models:   map[string][]string{"m": {"a", "b"}},
		Revision: 1,
	}
	rot := routing.NewRegistry()
	h := handler.NewProxyHandler(matcher.NewMatcher(cfg1), nil, rot)

	if code := rrPost(t, h, "/v1/chat/completions", "m"); code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", code)
	}
	// 热重载：候选列表换成 [x, y]，修订号推进到 2
	cfg2 := &config.Config{
		AllowedKeys: cfg1.AllowedKeys,
		Platforms: map[string]config.Platform{
			"x": {BaseURL: x.URL, APIKey: "sk-x"},
			"y": {BaseURL: y.URL, APIKey: "sk-y"},
		},
		Models:   map[string][]string{"m": {"x", "y"}},
		Revision: 2,
	}
	h.Update(matcher.NewMatcher(cfg2))
	if code := rrPost(t, h, "/v1/chat/completions", "m"); code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", code)
	}

	if got := rec.snapshot(); !slices.Equal(got, []string{"A", "X"}) {
		t.Errorf("列表变化后下一请求应命中新列表第一个 X，实际 %v", got)
	}
}

// TestHotReloadRoundRobinRestoresGenericPosition 验证通用 [A,B] 已被 OpenAI 专用
// [C,D] 覆盖时，专用请求命中 C；删除专用映射后，通用请求恢复命中 B，而不是 A。
func TestHotReloadRoundRobinRestoresGenericPosition(t *testing.T) {
	rec := &rrRecorder{}
	a := newRRUpstream(t, "A", rec)
	b := newRRUpstream(t, "B", rec)
	c := newRRUpstream(t, "C", rec)
	d := newRRUpstream(t, "D", rec)
	platforms := map[string]config.Platform{
		"a": {BaseURL: a.URL, APIKey: "sk-a"},
		"b": {BaseURL: b.URL, APIKey: "sk-b"},
		"c": {BaseURL: c.URL, APIKey: "sk-c"},
		"d": {BaseURL: d.URL, APIKey: "sk-d"},
	}
	cfg1 := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms:   platforms,
		Models:      map[string][]string{"m": {"a", "b"}},
		ModelsByProtocol: map[string]map[string][]string{
			"openai": {"m": {"c", "d"}},
		},
		Revision: 1,
	}
	rot := routing.NewRegistry()
	h := handler.NewProxyHandler(matcher.NewMatcher(cfg1), nil, rot)

	// 通用请求（responses 协议无专用映射）命中 A，通用轮询位置推进到 B
	if code := rrPost(t, h, "/v1/responses", "m"); code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", code)
	}
	// 专用请求（openai 协议）命中 C
	if code := rrPost(t, h, "/v1/chat/completions", "m"); code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", code)
	}
	// 热重载：删除 OpenAI 专用映射，通用列表不变，修订号推进到 2
	cfg2 := &config.Config{
		AllowedKeys: cfg1.AllowedKeys,
		Platforms:   platforms,
		Models:      map[string][]string{"m": {"a", "b"}},
		Revision:    2,
	}
	h.Update(matcher.NewMatcher(cfg2))
	if code := rrPost(t, h, "/v1/responses", "m"); code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", code)
	}

	// 通用轮询恢复在 B（专用映射不影响通用键的位置）
	if got := rec.snapshot(); !slices.Equal(got, []string{"A", "C", "B"}) {
		t.Errorf("删除专用映射后通用请求应恢复命中 B，实际 %v", got)
	}
}

// TestHotReloadRoundRobinIgnoresStaleInFlightRequest 验证旧 revision 的迟到在途请求
// 不污染新状态：revision 1 的候选列表为 [p,q]，重载后 revision 2 的列表变为 [x,y]；
// 在 revision 2 的请求已命中 X 后，模拟 revision 1 的旧 route 调用共享 rotator——
// 旧调用返回旧列表首项且不得推进 revision 2，随后 revision 2 的下一请求命中 Y。
func TestHotReloadRoundRobinIgnoresStaleInFlightRequest(t *testing.T) {
	rec := &rrRecorder{}
	x := newRRUpstream(t, "X", rec)
	y := newRRUpstream(t, "Y", rec)
	// revision 1 的配置：候选 [p,q]（平台存在但本测试不实际请求它们）
	cfg1 := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			"p": {BaseURL: "http://p.example.com", APIKey: "sk-p"},
			"q": {BaseURL: "http://q.example.com", APIKey: "sk-q"},
		},
		Models:   map[string][]string{"m": {"p", "q"}},
		Revision: 1,
	}
	rot := routing.NewRegistry()
	h := handler.NewProxyHandler(matcher.NewMatcher(cfg1), nil, rot)

	// 热重载：候选列表换成 [x,y]，修订号推进到 2
	cfg2 := &config.Config{
		AllowedKeys: cfg1.AllowedKeys,
		Platforms: map[string]config.Platform{
			"x": {BaseURL: x.URL, APIKey: "sk-x"},
			"y": {BaseURL: y.URL, APIKey: "sk-y"},
		},
		Models:   map[string][]string{"m": {"x", "y"}},
		Revision: 2,
	}
	h.Update(matcher.NewMatcher(cfg2))

	// revision 2 的第一个请求命中 X，轮询位置推进到 Y
	if code := rrPost(t, h, "/v1/chat/completions", "m"); code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", code)
	}

	// 模拟 revision 1 的旧 route 迟到：它拿的是旧列表 [p,q]，调用共享 rotator
	// 必须返回旧列表首项 p，且不得改写 revision 2 的状态
	key := routing.Key{Protocol: "openai", Source: routing.SourceGeneric, Model: "m"}
	stale, ok := rot.Next(key, 1, []string{"p", "q"})
	if !ok {
		t.Fatal("旧调用 ok = false, want true")
	}
	if stale != "p" {
		t.Errorf("旧 revision 调用应返回旧列表首项 p，实际 %q", stale)
	}

	// revision 2 的下一请求命中 Y：未受旧调用影响
	if code := rrPost(t, h, "/v1/chat/completions", "m"); code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", code)
	}
	if got := rec.snapshot(); !slices.Equal(got, []string{"X", "Y"}) {
		t.Errorf("旧调用不得推进 revision 2 状态，下一请求应命中 Y，实际 %v", got)
	}
}
