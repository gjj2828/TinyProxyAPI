// handler/proxy_test.go
package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gjj2828/TinyProxyAPI/config"
	"github.com/gjj2828/TinyProxyAPI/limiter"
	"github.com/gjj2828/TinyProxyAPI/matcher"
)

func TestProxyHandler_ServeHTTP(t *testing.T) {
	cfg := &config.Config{
		Default:     config.DefaultConfig{Platform: "nonexistent"},
		AllowedKeys: []string{"valid-key-001", "valid-key-002"},
		Platforms: map[string]config.Platform{
			"test": {BaseURL: "https://api.example.com", APIKey: "sk-test-key"},
		},
		Models: map[string]string{
			"test-model": "test",
		},
	}
	m := matcher.NewMatcher(cfg)
	h := NewProxyHandler(m, nil)

	// Test 404 for unknown model (fallback to nonexistent default platform)
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(`{"model":"unknown"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("expected 404, got %d", w.Code)
	}

	// Test 400 for invalid body
	req = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(`{invalid}`))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusBadRequest {
		t.Errorf("expected 400, got %d", w.Code)
	}

	// Test 401 for missing Authorization header
	req = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(`{"model":"test-model"}`))
	req.Header.Set("Content-Type", "application/json")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 for missing auth header, got %d", w.Code)
	}

	// Test 401 for invalid API key
	req = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(`{"model":"test-model"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer invalid-key")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 for invalid key, got %d", w.Code)
	}
}

func TestProxyHandler_ListModels(t *testing.T) {
	cfg := &config.Config{
		AllowedKeys: []string{"valid-key-001"},
		Platforms: map[string]config.Platform{
			"openai":    {BaseURL: "https://api.openai.com", APIKey: "sk-test"},
			"anthropic": {BaseURL: "https://api.anthropic.com", APIKey: "sk-test"},
		},
		Models: map[string]string{
			"gpt-4o":                   "openai",
			"gpt-4o-mini":              "openai",
			"claude-sonnet-4-20250514": "anthropic",
		},
	}
	m := matcher.NewMatcher(cfg)
	h := NewProxyHandler(m, nil)

	// Test 401 for missing Authorization header
	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 for missing auth, got %d", w.Code)
	}

	// Test 401 for invalid API key
	req = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer invalid-key")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 for invalid key, got %d", w.Code)
	}

	// Test 200 with valid key
	req = httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer valid-key-001")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Errorf("expected 200, got %d", w.Code)
	}

	// Verify response body structure
	var resp struct {
		Object string `json:"object"`
		Data   []struct {
			ID      string `json:"id"`
			Object  string `json:"object"`
			Created int64  `json:"created"`
			OwnedBy string `json:"owned_by"`
		} `json:"data"`
	}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("failed to decode response: %v", err)
	}
	if resp.Object != "list" {
		t.Errorf("expected object='list', got '%s'", resp.Object)
	}
	if len(resp.Data) != 3 {
		t.Errorf("expected 3 models, got %d", len(resp.Data))
	}
	// Verify first model by looking it up by ID (avoid relying on map iteration order)
	var gpt4o *struct {
		ID      string `json:"id"`
		Object  string `json:"object"`
		Created int64  `json:"created"`
		OwnedBy string `json:"owned_by"`
	}
	for i := range resp.Data {
		if resp.Data[i].ID == "gpt-4o" {
			gpt4o = &resp.Data[i]
			break
		}
	}
	if gpt4o == nil {
		t.Fatalf("expected model 'gpt-4o' in response, got %+v", resp.Data)
	}
	if gpt4o.OwnedBy != "openai" {
		t.Errorf("expected gpt-4o owned_by='openai', got '%s'", gpt4o.OwnedBy)
	}
	if gpt4o.Created != 1788944949 {
		t.Errorf("expected gpt-4o created=1788944949, got %d", gpt4o.Created)
	}
}

// TestProxyHandler_ProtocolRouting 验证各协议端点透传到上游同名路径，
// 并按上游协议设置正确的鉴权头（且不泄露客户端凭证）。
func TestProxyHandler_ProtocolRouting(t *testing.T) {
	type captured struct {
		path             string
		authorization    string
		apiKey           string
		anthropicVersion string
	}
	capturedCh := make(chan captured, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedCh <- captured{
			path:             r.URL.Path,
			authorization:    r.Header.Get("Authorization"),
			apiKey:           r.Header.Get("x-api-key"),
			anthropicVersion: r.Header.Get("anthropic-version"),
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			"up": {BaseURL: upstream.URL, APIKey: "sk-upstream"},
		},
		Models: map[string]string{
			"model-a": "up",
		},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil)

	cases := []struct {
		name          string
		path          string
		authHdr       string
		apiKeyHdr     string
		wantAnthropic bool   // 是否按 anthropic 协议向上游发凭证
		clientVersion string // 非空表示客户端自带 anthropic-version，期望原样透传
	}{
		{name: "responses", path: "/v1/responses", authHdr: "Bearer client-key"},
		{name: "openai", path: "/v1/chat/completions", authHdr: "Bearer client-key"},
		{name: "anthropic", path: "/v1/messages", apiKeyHdr: "client-key", wantAnthropic: true},
		{name: "anthropic_count_tokens", path: "/v1/messages/count_tokens", apiKeyHdr: "client-key", wantAnthropic: true},
		{name: "responses_input_tokens", path: "/v1/responses/input_tokens", authHdr: "Bearer client-key"},
		{name: "anthropic_count_tokens_client_version", path: "/v1/messages/count_tokens", apiKeyHdr: "client-key", wantAnthropic: true, clientVersion: "2024-10-22"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, tc.path, bytes.NewBufferString(`{"model":"model-a"}`))
			req.Header.Set("Content-Type", "application/json")
			if tc.authHdr != "" {
				req.Header.Set("Authorization", tc.authHdr)
			}
			if tc.apiKeyHdr != "" {
				req.Header.Set("x-api-key", tc.apiKeyHdr)
			}
			if tc.clientVersion != "" {
				req.Header.Set("anthropic-version", tc.clientVersion)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
			}

			got := <-capturedCh
			if got.path != tc.path {
				t.Errorf("expected upstream path %s, got %s", tc.path, got.path)
			}

			if tc.wantAnthropic {
				if got.apiKey != "sk-upstream" {
					t.Errorf("expected upstream x-api-key sk-upstream, got %q", got.apiKey)
				}
				if got.authorization != "" {
					t.Errorf("expected no Authorization forwarded, got %q", got.authorization)
				}
				if tc.clientVersion != "" {
					if got.anthropicVersion != tc.clientVersion {
						t.Errorf("expected client anthropic-version %q preserved, got %q", tc.clientVersion, got.anthropicVersion)
					}
				} else if got.anthropicVersion == "" {
					t.Errorf("expected default anthropic-version to be set")
				}
			} else {
				if got.authorization != "Bearer sk-upstream" {
					t.Errorf("expected upstream Authorization 'Bearer sk-upstream', got %q", got.authorization)
				}
				if got.apiKey != "" {
					t.Errorf("expected no x-api-key forwarded, got %q", got.apiKey)
				}
			}
		})
	}
}

// TestProxyHandler_EndpointRouting 验证端点分发：不支持的端点返回 404，
// 新端点上的鉴权失败返回 401、未知模型返回 404。
func TestProxyHandler_EndpointRouting(t *testing.T) {
	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			"up": {BaseURL: "https://api.example.com", APIKey: "sk-upstream"},
		},
		Models: map[string]string{
			"model-a": "up",
		},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil)

	// 不支持的端点 → 404
	req := httptest.NewRequest(http.MethodPost, "/v1/embeddings", bytes.NewBufferString(`{"model":"model-a"}`))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("expected 404 for unsupported endpoint, got %d", w.Code)
	}

	// 新端点鉴权失败 → 401
	for _, path := range []string{"/v1/chat/completions", "/v1/messages"} {
		req = httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(`{"model":"model-a"}`))
		req.Header.Set("Authorization", "Bearer wrong-key")
		w := httptest.NewRecorder()
		h.ServeHTTP(w, req)
		if w.Code != http.StatusUnauthorized {
			t.Errorf("expected 401 for %s with wrong key, got %d", path, w.Code)
		}
	}

	// 新端点上未知模型 → 404
	req = httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{"model":"nope"}`))
	req.Header.Set("Authorization", "Bearer client-key")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("expected 404 for unknown model on chat endpoint, got %d", w.Code)
	}
}

// TestProxyHandler_TokenEndpointGuards 钉住两个 token 计数端点的边界行为：
// 非 POST 方法与路径变体必须 404、缺 model 必须 404 且不落到上游、
// 双凭证头时白名单以 Authorization 为准且客户端 x-api-key 不泄露给上游。
func TestProxyHandler_TokenEndpointGuards(t *testing.T) {
	type captured struct {
		path          string
		authorization string
		apiKey        string
	}
	hitCh := make(chan captured, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hitCh <- captured{
			path:          r.URL.Path,
			authorization: r.Header.Get("Authorization"),
			apiKey:        r.Header.Get("x-api-key"),
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"input_tokens":14}`))
	}))
	defer upstream.Close()

	// drain 取出并清空已经到达上游的请求
	drain := func() []captured {
		var got []captured
		for {
			select {
			case c := <-hitCh:
				got = append(got, c)
			default:
				return got
			}
		}
	}

	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			"up": {BaseURL: upstream.URL, APIKey: "sk-upstream"},
		},
		Models: map[string]string{"model-a": "up"},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil)

	cases := []struct {
		name         string
		method       string
		path         string
		body         string
		authHdr      string
		apiKeyHdr    string
		wantCode     int
		wantErrMsg   string
		wantUpstream bool
	}{
		{name: "count_tokens_get_404", method: http.MethodGet, path: "/v1/messages/count_tokens", authHdr: "Bearer client-key", wantCode: http.StatusNotFound},
		{name: "input_tokens_get_404", method: http.MethodGet, path: "/v1/responses/input_tokens", authHdr: "Bearer client-key", wantCode: http.StatusNotFound},
		{name: "count_tokens_trailing_slash_404", method: http.MethodPost, path: "/v1/messages/count_tokens/", body: `{"model":"model-a"}`, authHdr: "Bearer client-key", wantCode: http.StatusNotFound},
		{name: "input_tokens_extra_segment_404", method: http.MethodPost, path: "/v1/responses/input_tokens/extra", body: `{"model":"model-a"}`, authHdr: "Bearer client-key", wantCode: http.StatusNotFound},
		{name: "count_tokens_missing_model_404", method: http.MethodPost, path: "/v1/messages/count_tokens", body: `{}`, authHdr: "Bearer client-key", wantCode: http.StatusNotFound, wantErrMsg: "model not configured"},
		{name: "input_tokens_missing_model_404", method: http.MethodPost, path: "/v1/responses/input_tokens", body: `{}`, authHdr: "Bearer client-key", wantCode: http.StatusNotFound, wantErrMsg: "model not configured"},
		{name: "count_tokens_bearer_wins_over_x_api_key", method: http.MethodPost, path: "/v1/messages/count_tokens", body: `{"model":"model-a"}`, authHdr: "Bearer client-key", apiKeyHdr: "wrong-key", wantCode: http.StatusOK, wantUpstream: true},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			drain()
			req := httptest.NewRequest(tc.method, tc.path, bytes.NewBufferString(tc.body))
			req.Header.Set("Content-Type", "application/json")
			if tc.authHdr != "" {
				req.Header.Set("Authorization", tc.authHdr)
			}
			if tc.apiKeyHdr != "" {
				req.Header.Set("x-api-key", tc.apiKeyHdr)
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)

			if w.Code != tc.wantCode {
				t.Fatalf("expected %d, got %d (%s)", tc.wantCode, w.Code, w.Body.String())
			}
			if tc.wantErrMsg != "" && !strings.Contains(w.Body.String(), tc.wantErrMsg) {
				t.Errorf("expected body to contain %q, got %s", tc.wantErrMsg, w.Body.String())
			}

			hits := drain()
			if tc.wantUpstream {
				if len(hits) != 1 {
					t.Fatalf("expected 1 upstream request, got %d", len(hits))
				}
				if hits[0].path != tc.path {
					t.Errorf("expected upstream path %s, got %s", tc.path, hits[0].path)
				}
				if hits[0].apiKey != "sk-upstream" {
					t.Errorf("expected upstream x-api-key sk-upstream, got %q", hits[0].apiKey)
				}
				if hits[0].authorization != "" {
					t.Errorf("expected no Authorization forwarded, got %q", hits[0].authorization)
				}
			} else if len(hits) != 0 {
				t.Errorf("expected no upstream request, got %d (%+v)", len(hits), hits)
			}
		})
	}
}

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

// newAuthorizedRequest 构造一个带合法客户端凭证的请求。
func newAuthorizedRequest(path, model string) *http.Request {
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(`{"model":"`+model+`"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-key")
	return req
}

// TestProxyHandler_QueuesRequestsBeyondRPM 验证超出 RPM 的请求在代理内部排队，
// 而不是被拒绝（没有 429，也没有超时）。
func TestProxyHandler_QueuesRequestsBeyondRPM(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)

	const window = 80 * time.Millisecond
	h, arrivals := newRateLimitedHandler(t, 2, window)

	post := func() {
		req := newAuthorizedRequest("/v1/responses", "model-a")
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

// TestProxyHandler_SharedQuotaAcrossModels 验证同一平台下的不同模型共享同一份配额。
func TestProxyHandler_SharedQuotaAcrossModels(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)

	const window = 80 * time.Millisecond
	h, arrivals := newRateLimitedHandler(t, 1, window)

	post := func(model string) {
		req := newAuthorizedRequest("/v1/responses", model)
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

// TestProxyHandler_TokenCountEndpointConsumesQuota 验证 token 计数端点
// 同样是发往上游的请求，占用配额。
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
	req := newAuthorizedRequest("/v1/responses", "model-a")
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

// TestProxyHandler_LocalAuthFailureDoesNotConsumeQuota 验证本地 401 不消耗配额。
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
	good := newAuthorizedRequest("/v1/responses", "model-a")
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

// quotaTestWindow 是「本地错误路径 / 上游错误路径」这批测试使用的滚动窗口长度。
// 取 300ms 是为了不因调度抖动而假失败：窗口太短时，一次 GC 停顿就可能让
// 窗口计数滑出窗口，断言便不再反映真实语义。
const quotaTestWindow = 300 * time.Millisecond

// newQuotaTestHandler 构造一个带限流注册表的 handler，以及一个统计上游收到
// 多少请求的上游桩（upstreamStatus 是上游桩返回的状态码）。
// build 拿到上游地址后返回配置，测试据此设置各平台的 rpm。
func newQuotaTestHandler(t *testing.T, upstreamStatus int, build func(baseURL string) *config.Config) (*ProxyHandler, *atomic.Int64) {
	t.Helper()
	var hits atomic.Int64
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits.Add(1)
		w.WriteHeader(upstreamStatus)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(upstream.Close)

	cfg := build(upstream.URL)
	registry := limiter.NewRegistry(quotaTestWindow)
	limits := make(map[string]int, len(cfg.Platforms))
	for id, p := range cfg.Platforms {
		limits[id] = p.RPM
	}
	registry.SetLimits(limits)
	return NewProxyHandler(matcher.NewMatcher(cfg), registry), &hits
}

// TestProxyHandler_LocalRoutingErrorDoesNotConsumeQuota 验证本地直接失败的 404
//（模型未配置 / 平台不存在）不消耗配额：请求根本没发往上游，
// 也就没有理由占掉一个 RPM 名额。
func TestProxyHandler_LocalRoutingErrorDoesNotConsumeQuota(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)

	cases := []struct {
		name     string
		badModel string
		wantMsg  string
		build    func(baseURL string) *config.Config
	}{
		{
			name:     "model_not_configured",
			badModel: "not-configured",
			wantMsg:  "model not configured",
			build: func(baseURL string) *config.Config {
				return &config.Config{
					AllowedKeys: []string{"client-key"},
					// 没有 [default].platform：未配置的模型直接 404。
					Platforms: map[string]config.Platform{
						"up": {BaseURL: baseURL, APIKey: "sk-upstream", RPM: 1},
					},
					Models: map[string]string{"ok-model": "up"},
				}
			},
		},
		{
			name:     "platform_not_found",
			badModel: "model-a",
			wantMsg:  "platform not found",
			build: func(baseURL string) *config.Config {
				return &config.Config{
					AllowedKeys: []string{"client-key"},
					Default:     config.DefaultConfig{Platform: "up"},
					Platforms: map[string]config.Platform{
						"up": {BaseURL: baseURL, APIKey: "sk-upstream", RPM: 1},
					},
					// model-a 指向一个不存在的平台 → 404。
					Models: map[string]string{"ok-model": "up", "model-a": "gone"},
				}
			},
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			h, hits := newQuotaTestHandler(t, http.StatusOK, tc.build)

			bad := newAuthorizedRequest("/v1/responses", tc.badModel)
			badResp := httptest.NewRecorder()
			h.ServeHTTP(badResp, bad)
			if badResp.Code != http.StatusNotFound {
				t.Fatalf("期望 404，实际 %d (%s)", badResp.Code, badResp.Body.String())
			}
			if !strings.Contains(badResp.Body.String(), tc.wantMsg) {
				t.Errorf("响应体应包含 %q，实际：%s", tc.wantMsg, badResp.Body.String())
			}
			if n := hits.Load(); n != 0 {
				t.Errorf("本地 404 的请求不应发往上游，实际收到 %d 个", n)
			}

			count, queue := h.limiters.Stats("up")
			if count != 0 {
				t.Errorf("本地 404 的请求不应消耗配额，窗口计数期望 0，实际 %d", count)
			}
			if queue != 0 {
				t.Errorf("本地 404 的请求不应排队，等待队列期望 0，实际 %d", queue)
			}

			// 配额没被吃掉：紧接着的正常请求应当立刻放行。
			start := time.Now()
			ok := newAuthorizedRequest("/v1/responses", "ok-model")
			okResp := httptest.NewRecorder()
			h.ServeHTTP(okResp, ok)
			elapsed := time.Since(start)
			if okResp.Code != http.StatusOK {
				t.Fatalf("期望 200，实际 %d", okResp.Code)
			}
			if elapsed > quotaTestWindow/2 {
				t.Errorf("本地 404 的请求不应消耗配额，后续请求却被延迟了 %v", elapsed)
			}
			if n := hits.Load(); n != 1 {
				t.Errorf("上游应只收到 1 个请求，实际 %d", n)
			}
		})
	}
}

// TestProxyHandler_InvalidBodyDoesNotConsumeQuota 验证 body 解析失败（400）
// 不消耗配额：请求根本没发往上游。
func TestProxyHandler_InvalidBodyDoesNotConsumeQuota(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)

	h, hits := newQuotaTestHandler(t, http.StatusOK, func(baseURL string) *config.Config {
		return &config.Config{
			AllowedKeys: []string{"client-key"},
			Default:     config.DefaultConfig{Platform: "up"},
			Platforms: map[string]config.Platform{
				"up": {BaseURL: baseURL, APIKey: "sk-upstream", RPM: 1},
			},
			Models: map[string]string{"ok-model": "up"},
		}
	})

	bad := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(`{invalid json`))
	bad.Header.Set("Content-Type", "application/json")
	bad.Header.Set("Authorization", "Bearer client-key")
	badResp := httptest.NewRecorder()
	h.ServeHTTP(badResp, bad)
	if badResp.Code != http.StatusBadRequest {
		t.Fatalf("期望 400，实际 %d (%s)", badResp.Code, badResp.Body.String())
	}
	if n := hits.Load(); n != 0 {
		t.Errorf("本地 400 的请求不应发往上游，实际收到 %d 个", n)
	}

	count, queue := h.limiters.Stats("up")
	if count != 0 {
		t.Errorf("本地 400 的请求不应消耗配额，窗口计数期望 0，实际 %d", count)
	}
	if queue != 0 {
		t.Errorf("本地 400 的请求不应排队，等待队列期望 0，实际 %d", queue)
	}

	// 配额没被吃掉：紧接着的正常请求应当立刻放行。
	start := time.Now()
	ok := newAuthorizedRequest("/v1/responses", "ok-model")
	okResp := httptest.NewRecorder()
	h.ServeHTTP(okResp, ok)
	elapsed := time.Since(start)
	if okResp.Code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", okResp.Code)
	}
	if elapsed > quotaTestWindow/2 {
		t.Errorf("本地 400 的请求不应消耗配额，后续请求却被延迟了 %v", elapsed)
	}
	if n := hits.Load(); n != 1 {
		t.Errorf("上游应只收到 1 个请求，实际 %d", n)
	}
}

// TestProxyHandler_UpstreamErrorConsumesQuota 验证放行到上游之后，
// 即使上游返回 5xx，这个请求也已经发出去了，仍然计入配额。
func TestProxyHandler_UpstreamErrorConsumesQuota(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)

	h, hits := newQuotaTestHandler(t, http.StatusInternalServerError, func(baseURL string) *config.Config {
		return &config.Config{
			AllowedKeys: []string{"client-key"},
			Platforms: map[string]config.Platform{
				"up": {BaseURL: baseURL, APIKey: "sk-upstream", RPM: 1},
			},
			Models: map[string]string{"ok-model": "up"},
		}
	})

	first := newAuthorizedRequest("/v1/responses", "ok-model")
	firstResp := httptest.NewRecorder()
	h.ServeHTTP(firstResp, first)
	if firstResp.Code != http.StatusInternalServerError {
		t.Fatalf("上游的 500 应原样透传给客户端，期望 500，实际 %d", firstResp.Code)
	}
	if n := hits.Load(); n != 1 {
		t.Fatalf("上游应收到 1 个请求，实际 %d", n)
	}

	count, queue := h.limiters.Stats("up")
	if count != 1 {
		t.Errorf("上游 5xx 也应计入配额，窗口计数期望 1，实际 %d", count)
	}
	if queue != 0 {
		t.Errorf("第一个请求不应还在排队，等待队列期望 0，实际 %d", queue)
	}

	// 配额已被占掉：第二个请求必须排队等到窗口腾出空位。
	start := time.Now()
	second := newAuthorizedRequest("/v1/responses", "ok-model")
	secondResp := httptest.NewRecorder()
	h.ServeHTTP(secondResp, second)
	elapsed := time.Since(start)
	if secondResp.Code != http.StatusInternalServerError {
		t.Fatalf("期望 500，实际 %d", secondResp.Code)
	}
	if elapsed < quotaTestWindow/2 {
		t.Errorf("上游错误请求已占用配额，后续请求应排队等待，实际只延迟了 %v", elapsed)
	}
	if n := hits.Load(); n != 2 {
		t.Errorf("上游应收到 2 个请求，实际 %d", n)
	}
}

// TestProxyHandler_ClientDisconnectWhileQueued 验证排队期间客户端断开时，
// handler 立即结束且不会把请求发往上游。
func TestProxyHandler_ClientDisconnectWhileQueued(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)

	// 窗口取 2s：本测试只依赖「取消时槽位尚未腾出」这一条，
	// 窗口越长越不容易在 cancel 之前被放行，测试本身耗时不变。
	const window = 2 * time.Second
	h, arrivals := newRateLimitedHandler(t, 1, window)

	// 第一个请求占用配额。
	first := newAuthorizedRequest("/v1/responses", "model-a")
	firstResp := httptest.NewRecorder()
	h.ServeHTTP(firstResp, first)
	if firstResp.Code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", firstResp.Code)
	}
	// 排空通道：第一个请求已经在上游留下了一条到达记录，
	// 不读走它的话，后面的「不应有新到达」断言会误判成被取消的请求发了上游。
	select {
	case <-arrivals:
	case <-time.After(time.Second):
		t.Fatal("上游未收到第一个请求")
	}

	// 第二个请求排队期间客户端断开。
	ctx, cancel := context.WithCancel(context.Background())
	second := newAuthorizedRequest("/v1/responses", "model-a").WithContext(ctx)
	rec := httptest.NewRecorder()
	done := make(chan struct{})
	go func() {
		defer close(done)
		h.ServeHTTP(rec, second)
	}()

	waitForQueue(t, h)
	cancel()

	select {
	case <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("客户端断开后 handler 应立即结束")
	}

	// 客户端断开时不写任何响应。
	// 注意：httptest.ResponseRecorder 的 Code 默认就是 200，不能用它判断「没写响应」，
	// 只有 Body.Len() 可用。
	if rec.Body.Len() != 0 {
		t.Errorf("客户端断开时不应写响应，实际写入 %d 字节: %s", rec.Body.Len(), rec.Body.String())
	}

	// 断开的请求不应打到上游
	time.Sleep(100 * time.Millisecond)
	select {
	case at := <-arrivals:
		t.Errorf("断开的请求不应发往上游，但收到了到达记录 %v", at)
	default:
	}
}

// TestProxyHandler_UnlimitedPlatformDoesNotAcquireSlot 验证未配置 rpm
// （platform.RPM == 0）的平台完全不申请槽位：即使注册表里存在该平台的真实限流器，
// 额度也不会被消耗。
func TestProxyHandler_UnlimitedPlatformDoesNotAcquireSlot(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)

	arrivals := make(chan time.Time, 4)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		arrivals <- time.Now()
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(upstream.Close)

	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			// RPM 未配置（0）= 不限流。
			"up": {BaseURL: upstream.URL, APIKey: "sk-upstream"},
		},
		Models: map[string]string{"model-a": "up"},
	}
	registry := limiter.NewRegistry(time.Second)
	// 注册表里为该平台预建一个**上限为 5** 的真实限流器：
	// 只有限流器真的被 Acquire 过，窗口计数才会增加。
	// 若用上限 0 的限流器，limiter 的 limit<=0 分支不记账，
	// 窗口计数恒为 0，就无法区分「没调用 Acquire」和「调用了但没记账」。
	registry.SetLimits(map[string]int{"up": 5})
	h := NewProxyHandler(matcher.NewMatcher(cfg), registry)

	req := newAuthorizedRequest("/v1/responses", "model-a")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", w.Code)
	}

	select {
	case <-arrivals:
	case <-time.After(time.Second):
		t.Fatal("上游未收到请求")
	}

	count, queue := h.limiters.Stats("up")
	if count != 0 {
		t.Errorf("未配置 rpm 的平台不应消耗额度，窗口计数期望 0，实际 %d", count)
	}
	if queue != 0 {
		t.Errorf("未配置 rpm 的平台不应排队，等待队列期望 0，实际 %d", queue)
	}
}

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
