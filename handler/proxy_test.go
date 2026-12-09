// handler/proxy_test.go
package handler

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/gjj2828/TinyProxyAPI/config"
	"github.com/gjj2828/TinyProxyAPI/limiter"
	"github.com/gjj2828/TinyProxyAPI/matcher"
	"github.com/gjj2828/TinyProxyAPI/routing"
)

func TestProxyHandler_ServeHTTP(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

	cfg := &config.Config{
		Default:     config.DefaultConfig{Platform: "nonexistent"},
		AllowedKeys: []string{"valid-key-001", "valid-key-002"},
		Platforms: map[string]config.Platform{
			"test": {BaseURL: "https://api.example.com", APIKey: "sk-test-key"},
		},
		Models: map[string][]string{
			"test-model": {"test"},
		},
	}
	m := matcher.NewMatcher(cfg)
	h := NewProxyHandler(m, nil, nil)

	// 鉴权先于轮询：未知模型回退默认平台拿到候选后，无凭证的请求在鉴权环节先失败 —— 401 而非 404
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(`{"model":"unknown"}`))
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 for missing auth before rotation, got %d", w.Code)
	}

	// 合法 Key + 未知平台：默认平台 "nonexistent" 不在 [platforms] 中 → 404
	req = httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(`{"model":"unknown"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer valid-key-001")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusNotFound {
		t.Errorf("expected 404 for unknown platform, got %d", w.Code)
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
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

	cfg := &config.Config{
		AllowedKeys: []string{"valid-key-001"},
		Platforms: map[string]config.Platform{
			"openai":    {BaseURL: "https://api.openai.com", APIKey: "sk-test"},
			"anthropic": {BaseURL: "https://api.anthropic.com", APIKey: "sk-test"},
		},
		Models: map[string][]string{
			"gpt-4o":                   {"openai"},
			"gpt-4o-mini":              {"openai"},
			"claude-sonnet-4-20250514": {"anthropic"},
		},
	}
	m := matcher.NewMatcher(cfg)
	h := NewProxyHandler(m, nil, nil)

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
		Models: map[string][]string{
			"model-a": {"up"},
		},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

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
		{name: "alpha_search", path: "/v1/alpha/search", authHdr: "Bearer client-key"},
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

			got := recvUpstream(t, capturedCh)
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
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			"up": {BaseURL: "https://api.example.com", APIKey: "sk-upstream"},
		},
		Models: map[string][]string{
			"model-a": {"up"},
		},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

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

// TestProxyHandler_AlphaSearchPassthrough 验证 Codex standalone 联网搜索端点
// /v1/alpha/search：按 responses 段解析平台、请求体与响应体原样透传、
// 客户端凭证不泄露、未知模型与非法方法不落到上游。
func TestProxyHandler_AlphaSearchPassthrough(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

	type captured struct {
		path          string
		body          string
		authorization string
		apiKey        string
	}
	hitCh := make(chan captured, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		hitCh <- captured{
			path:          r.URL.Path,
			body:          string(raw),
			authorization: r.Header.Get("Authorization"),
			apiKey:        r.Header.Get("x-api-key"),
		}
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"encrypted_output":"opaque","output":"search result","results":[{"type":"text_result","url":"https://example.com/news","title":"Example News"}]}`))
	}))
	defer upstream.Close()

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
		// 只有 responses 段配了 model-a：alpha/search 归 responses 段才能命中。
		ModelsByProtocol: map[string]map[string][]string{
			"responses": {"model-a": {"up"}},
			"openai":    {"model-b": {"up"}},
		},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	// 正常请求：请求体与响应体原样透传
	body := `{"id":"sess-1","model":"model-a","commands":{"search_query":[{"q":"Go 1.25 release"}]},"settings":{"allowed_callers":["direct"],"external_web_access":true}}`
	req := httptest.NewRequest(http.MethodPost, "/v1/alpha/search", bytes.NewBufferString(body))
	req.Header.Set("Authorization", "Bearer client-key")
	req.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	if !strings.Contains(w.Body.String(), `"output":"search result"`) {
		t.Errorf("expected upstream response body passed through, got %s", w.Body.String())
	}
	if !strings.Contains(w.Body.String(), "https://example.com/news") {
		t.Errorf("expected results passed through, got %s", w.Body.String())
	}

	hits := drain()
	if len(hits) != 1 {
		t.Fatalf("expected 1 upstream hit, got %d", len(hits))
	}
	if hits[0].path != "/v1/alpha/search" {
		t.Errorf("expected upstream path /v1/alpha/search, got %s", hits[0].path)
	}
	if hits[0].body != body {
		t.Errorf("expected request body passed through unchanged, got %s", hits[0].body)
	}
	if hits[0].authorization != "Bearer sk-upstream" {
		t.Errorf("expected upstream Authorization 'Bearer sk-upstream', got %q", hits[0].authorization)
	}
	if hits[0].apiKey != "" {
		t.Errorf("expected no x-api-key forwarded, got %q", hits[0].apiKey)
	}

	// 未知模型 → 404，且不落到上游
	req = httptest.NewRequest(http.MethodPost, "/v1/alpha/search", bytes.NewBufferString(`{"model":"model-b"}`))
	req.Header.Set("Authorization", "Bearer client-key")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("expected 404 for model mapped only in openai segment, got %d (%s)", w.Code, w.Body.String())
	}
	if hits := drain(); len(hits) != 0 {
		t.Errorf("expected no upstream hit for unknown model, got %d", len(hits))
	}

	// 非 POST → 404，且不落到上游
	req = httptest.NewRequest(http.MethodGet, "/v1/alpha/search", nil)
	req.Header.Set("Authorization", "Bearer client-key")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusNotFound {
		t.Errorf("expected 404 for GET /v1/alpha/search, got %d", w.Code)
	}
	if hits := drain(); len(hits) != 0 {
		t.Errorf("expected no upstream hit for GET, got %d", len(hits))
	}

	// 鉴权失败 → 401，且不落到上游
	req = httptest.NewRequest(http.MethodPost, "/v1/alpha/search", bytes.NewBufferString(`{"model":"model-a"}`))
	req.Header.Set("Authorization", "Bearer wrong-key")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusUnauthorized {
		t.Errorf("expected 401 for wrong key, got %d", w.Code)
	}
	if hits := drain(); len(hits) != 0 {
		t.Errorf("expected no upstream hit for unauthorized request, got %d", len(hits))
	}
}

// TestProxyHandler_TokenEndpointGuards 钉住两个 token 计数端点的边界行为：
// 非 POST 方法与路径变体必须 404、缺 model 必须 404 且不落到上游、
// 双凭证头时白名单以 Authorization 为准且客户端 x-api-key 不泄露给上游。
func TestProxyHandler_TokenEndpointGuards(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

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
		Models: map[string][]string{"model-a": {"up"}},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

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
		Models: map[string][]string{"model-a": {"up"}, "model-b": {"up"}},
	}
	registry := limiter.NewRegistry(window)
	registry.SetLimits(map[string]int{"up": rpm})
	return NewProxyHandler(matcher.NewMatcher(cfg), registry, nil), arrivals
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
	return NewProxyHandler(matcher.NewMatcher(cfg), registry, nil), &hits
}

// TestProxyHandler_LocalRoutingErrorDoesNotConsumeQuota 验证本地直接失败的 404
// （模型未配置 / 平台不存在）不消耗配额：请求根本没发往上游，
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
					Models: map[string][]string{"ok-model": {"up"}},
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
					Models: map[string][]string{"ok-model": {"up"}, "model-a": {"gone"}},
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
			Models: map[string][]string{"ok-model": {"up"}},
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
			Models: map[string][]string{"ok-model": {"up"}},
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
		Models: map[string][]string{"model-a": {"up"}},
	}
	registry := limiter.NewRegistry(time.Second)
	// 注册表里为该平台预建一个**上限为 5** 的真实限流器：
	// 只有限流器真的被 Acquire 过，窗口计数才会增加。
	// 若用上限 0 的限流器，limiter 的 limit<=0 分支不记账，
	// 窗口计数恒为 0，就无法区分「没调用 Acquire」和「调用了但没记账」。
	registry.SetLimits(map[string]int{"up": 5})
	h := NewProxyHandler(matcher.NewMatcher(cfg), registry, nil)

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

// fakeLimiter 是 handler 内部 rateLimiter 接口的假实现，
// 注入指定错误或取消，用于验证限流错误路径。
type fakeLimiter struct {
	err        error
	acquires   int
	platformID string
	rpm        int
}

func (f *fakeLimiter) Acquire(ctx context.Context, platformID string, rpm int) (limiter.Result, error) {
	f.acquires++
	f.platformID = platformID
	f.rpm = rpm
	if f.err != nil {
		return limiter.Result{}, f.err
	}
	return limiter.Result{}, nil
}

func (f *fakeLimiter) Stats(platformID string) (int, int) {
	return 0, 0
}

// recordingWriter 在 httptest.ResponseRecorder 外面套一层，
// 记录 handler 是否**显式**写过响应头或正文（区分于 Go server 的隐式空响应）。
type recordingWriter struct {
	*httptest.ResponseRecorder
	headerWritten bool
	bodyWritten   bool
}

func (w *recordingWriter) WriteHeader(statusCode int) {
	w.headerWritten = true
	w.ResponseRecorder.WriteHeader(statusCode)
}

func (w *recordingWriter) Write(p []byte) (int, error) {
	w.bodyWritten = true
	return w.ResponseRecorder.Write(p)
}

func (w *recordingWriter) wroteAnything() bool {
	return w.headerWritten || w.bodyWritten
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

// hitRecorder 线程安全地记录每个上游收到的请求（按名称）。
type hitRecorder struct {
	mu   sync.Mutex
	hits []string
}

func (h *hitRecorder) record(name string) {
	h.mu.Lock()
	h.hits = append(h.hits, name)
	h.mu.Unlock()
}

// snapshot 返回当前命中序列的副本。
func (h *hitRecorder) snapshot() []string {
	h.mu.Lock()
	defer h.mu.Unlock()
	out := make([]string, len(h.hits))
	copy(out, h.hits)
	return out
}

// count 返回名为 name 的上游的命中次数。
func (h *hitRecorder) count(name string) int {
	h.mu.Lock()
	defer h.mu.Unlock()
	n := 0
	for _, got := range h.hits {
		if got == name {
			n++
		}
	}
	return n
}

// newUpstream 启动一个记录命中的本地上游（名称用于断言轮询顺序），
// 并把到达记录写入共享的 hitRecorder。
func newUpstream(t *testing.T, name string, rec *hitRecorder, status int) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec.record(name)
		w.WriteHeader(status)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	t.Cleanup(srv.Close)
	return srv
}

// rrPost 向 handler 发一个带 Bearer 凭证的 POST 请求，返回响应记录器。
// auth 传空字符串表示不带凭证头（缺 Key 场景）。
func rrPost(t *testing.T, h *ProxyHandler, path, model, auth string) *httptest.ResponseRecorder {
	t.Helper()
	req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(`{"model":"`+model+`"}`))
	req.Header.Set("Content-Type", "application/json")
	if auth != "" {
		req.Header.Set("Authorization", "Bearer "+auth)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	return w
}

// rrConfig 构造轮询测试的公共配置骨架：白名单 client-key，给定平台与模型候选列表。
func rrConfig(platforms map[string]config.Platform, models map[string][]string) *config.Config {
	return &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms:   platforms,
		Models:      models,
	}
}

// TestProxyHandlerRoundRobinAcrossPlatforms 验证两个上游依次收到 4 个请求，
// 上游观察到的顺序是 A, B, A, B。
func TestProxyHandlerRoundRobinAcrossPlatforms(t *testing.T) {
	rec := &hitRecorder{}
	a := newUpstream(t, "A", rec, http.StatusOK)
	b := newUpstream(t, "B", rec, http.StatusOK)
	cfg := rrConfig(map[string]config.Platform{
		"a": {BaseURL: a.URL, APIKey: "sk-a"},
		"b": {BaseURL: b.URL, APIKey: "sk-b"},
	}, map[string][]string{"m": {"a", "b"}})
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	for i := 0; i < 4; i++ {
		if w := rrPost(t, h, "/v1/chat/completions", "m", "client-key"); w.Code != http.StatusOK {
			t.Fatalf("请求 %d：期望 200，实际 %d", i+1, w.Code)
		}
	}
	if got := rec.snapshot(); !slices.Equal(got, []string{"A", "B", "A", "B"}) {
		t.Errorf("上游请求顺序应为 A,B,A,B，实际 %v", got)
	}
}

// TestProxyHandlerNoRetryAfterUpstreamFailure 验证零重试：A 返回 500 时
// 响应仍为 500，B 的命中数为 0（不做故障转移）。
func TestProxyHandlerNoRetryAfterUpstreamFailure(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

	rec := &hitRecorder{}
	a := newUpstream(t, "A", rec, http.StatusInternalServerError)
	b := newUpstream(t, "B", rec, http.StatusOK)
	cfg := rrConfig(map[string]config.Platform{
		"a": {BaseURL: a.URL, APIKey: "sk-a"},
		"b": {BaseURL: b.URL, APIKey: "sk-b"},
	}, map[string][]string{"m": {"a", "b"}})
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	// 第 1 个请求轮到 A：500 原样透传，不重试 B
	if w := rrPost(t, h, "/v1/chat/completions", "m", "client-key"); w.Code != http.StatusInternalServerError {
		t.Fatalf("上游 500 应原样透传，期望 500，实际 %d", w.Code)
	}
	if n := rec.count("B"); n != 0 {
		t.Errorf("零重试：B 的命中数应为 0，实际 %d", n)
	}

	// 第 2 个请求才轮到 B
	if w := rrPost(t, h, "/v1/chat/completions", "m", "client-key"); w.Code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", w.Code)
	}
	if got := rec.snapshot(); !slices.Equal(got, []string{"A", "B"}) {
		t.Errorf("上游命中顺序应为 A,B，实际 %v", got)
	}
}

// TestProxyHandlerConnectionFailureDoesNotFailOver 验证零重试：A 不可连接时
// 响应为 502，B 的命中数为 0。
func TestProxyHandlerConnectionFailureDoesNotFailOver(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

	rec := &hitRecorder{}
	// A 不可连接：用已关闭的上游地址
	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()
	b := newUpstream(t, "B", rec, http.StatusOK)
	cfg := rrConfig(map[string]config.Platform{
		"a": {BaseURL: deadURL, APIKey: "sk-a"},
		"b": {BaseURL: b.URL, APIKey: "sk-b"},
	}, map[string][]string{"m": {"a", "b"}})
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	if w := rrPost(t, h, "/v1/chat/completions", "m", "client-key"); w.Code != http.StatusBadGateway {
		t.Fatalf("连接失败应返回 502，实际 %d", w.Code)
	}
	if n := rec.count("B"); n != 0 {
		t.Errorf("连接失败不故障转移：B 的命中数应为 0，实际 %d", n)
	}
}

// TestProxyHandlerAuthFailureDoesNotAdvanceRotation 验证 401 不推进轮询位置：
// 错误 Key 请求返回 401 后，正确 Key 的请求仍走候选列表第一个 platform。
func TestProxyHandlerAuthFailureDoesNotAdvanceRotation(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

	rec := &hitRecorder{}
	a := newUpstream(t, "A", rec, http.StatusOK)
	b := newUpstream(t, "B", rec, http.StatusOK)
	cfg := rrConfig(map[string]config.Platform{
		"a": {BaseURL: a.URL, APIKey: "sk-a"},
		"b": {BaseURL: b.URL, APIKey: "sk-b"},
	}, map[string][]string{"m": {"a", "b"}})
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	// 错误 Key：401，轮询位置不得推进
	if w := rrPost(t, h, "/v1/chat/completions", "m", "wrong-key"); w.Code != http.StatusUnauthorized {
		t.Fatalf("错误 Key 应返回 401，实际 %d", w.Code)
	}
	// 正确 Key：仍命中候选列表第一个 platform（A）
	if w := rrPost(t, h, "/v1/chat/completions", "m", "client-key"); w.Code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", w.Code)
	}
	if got := rec.snapshot(); !slices.Equal(got, []string{"A"}) {
		t.Errorf("401 后正确请求应命中第一个候选 A，实际 %v", got)
	}
}

// TestProxyHandlerMissingPlatformAfterAuthAdvancesRotation 验证未知平台在鉴权后
// 本地 404 且轮询位置已推进：候选为 ["missing", "up"] 时，无 Key 返回 401；
// 正确 Key 返回 404（missing 不在 [platforms]）；再一个正确 Key 请求命中 up。
func TestProxyHandlerMissingPlatformAfterAuthAdvancesRotation(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

	rec := &hitRecorder{}
	up := newUpstream(t, "up", rec, http.StatusOK)
	cfg := rrConfig(map[string]config.Platform{
		"up": {BaseURL: up.URL, APIKey: "sk-up"},
	}, map[string][]string{"m": {"missing", "up"}})
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	// 无 Key：401
	if w := rrPost(t, h, "/v1/chat/completions", "m", ""); w.Code != http.StatusUnauthorized {
		t.Fatalf("无 Key 应返回 401，实际 %d", w.Code)
	}
	// 正确 Key：第一个候选 missing 不存在 → 404，且不访问上游
	w := rrPost(t, h, "/v1/chat/completions", "m", "client-key")
	if w.Code != http.StatusNotFound {
		t.Fatalf("未知平台应返回 404，实际 %d", w.Code)
	}
	if !strings.Contains(w.Body.String(), "missing") {
		t.Errorf("404 错误体应包含实际 ID missing，实际：%s", w.Body.String())
	}
	// 轮询位置已推进：下一个正确 Key 请求命中 up
	if w := rrPost(t, h, "/v1/chat/completions", "m", "client-key"); w.Code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", w.Code)
	}
	if n := rec.count("up"); n != 1 {
		t.Errorf("up 的命中数应为 1，实际 %d", n)
	}
}

// TestProxyHandlerGenericAndProtocolRotationAreIndependent 验证同名模型的
// 通用列表 [A,B] 与 OpenAI 专用列表 [C,D] 各自独立轮询：
// OpenAI 请求依次命中 C,D；Responses 请求依次命中 A,B。
func TestProxyHandlerGenericAndProtocolRotationAreIndependent(t *testing.T) {
	rec := &hitRecorder{}
	a := newUpstream(t, "A", rec, http.StatusOK)
	b := newUpstream(t, "B", rec, http.StatusOK)
	c := newUpstream(t, "C", rec, http.StatusOK)
	d := newUpstream(t, "D", rec, http.StatusOK)
	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			"a": {BaseURL: a.URL, APIKey: "sk-a"},
			"b": {BaseURL: b.URL, APIKey: "sk-b"},
			"c": {BaseURL: c.URL, APIKey: "sk-c"},
			"d": {BaseURL: d.URL, APIKey: "sk-d"},
		},
		Models: map[string][]string{"m": {"a", "b"}},
		ModelsByProtocol: map[string]map[string][]string{
			"openai": {"m": {"c", "d"}},
		},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	// OpenAI（/v1/chat/completions）走专用列表，依次 C、D
	for i := 0; i < 2; i++ {
		if w := rrPost(t, h, "/v1/chat/completions", "m", "client-key"); w.Code != http.StatusOK {
			t.Fatalf("openai 请求 %d：期望 200，实际 %d", i+1, w.Code)
		}
	}
	// Responses（/v1/responses）走通用列表，依次 A、B
	for i := 0; i < 2; i++ {
		if w := rrPost(t, h, "/v1/responses", "m", "client-key"); w.Code != http.StatusOK {
			t.Fatalf("responses 请求 %d：期望 200，实际 %d", i+1, w.Code)
		}
	}
	if got := rec.snapshot(); !slices.Equal(got, []string{"C", "D", "A", "B"}) {
		t.Errorf("上游命中顺序应为 C,D,A,B，实际 %v", got)
	}
}

// TestProxyHandlerGenericRotationIsPerProtocol 验证同一通用列表 [A,B] 下
// 各协议内部严格轮询且协议间独立：OpenAI 两次命中 A,B；Anthropic 两次命中 A,B。
func TestProxyHandlerGenericRotationIsPerProtocol(t *testing.T) {
	rec := &hitRecorder{}
	a := newUpstream(t, "A", rec, http.StatusOK)
	b := newUpstream(t, "B", rec, http.StatusOK)
	cfg := rrConfig(map[string]config.Platform{
		"a": {BaseURL: a.URL, APIKey: "sk-a"},
		"b": {BaseURL: b.URL, APIKey: "sk-b"},
	}, map[string][]string{"m": {"a", "b"}})
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	// OpenAI 下连续两次命中 A、B
	for i := 0; i < 2; i++ {
		if w := rrPost(t, h, "/v1/chat/completions", "m", "client-key"); w.Code != http.StatusOK {
			t.Fatalf("openai 请求 %d：期望 200，实际 %d", i+1, w.Code)
		}
	}
	// Anthropic 下第一次命中 A、第二次命中 B（与 OpenAI 的轮询互不影响）
	for i := 0; i < 2; i++ {
		if w := rrPost(t, h, "/v1/messages", "m", "client-key"); w.Code != http.StatusOK {
			t.Fatalf("anthropic 请求 %d：期望 200，实际 %d", i+1, w.Code)
		}
	}
	if got := rec.snapshot(); !slices.Equal(got, []string{"A", "B", "A", "B"}) {
		t.Errorf("上游命中顺序应为 A,B,A,B（每协议内部独立轮询），实际 %v", got)
	}
}

// TestProxyHandlerRPMDoesNotSkipSelectedPlatform 验证轮询选中的平台被限流时，
// 请求排队等待该平台的槽位，而不是跳到下一个候选：
// 列表 [A,B] 且 A 的 RPM 为 1、B 不限流时，前两次请求依次选择 A、B；
// 第三次必须等待 A 的槽位，等待期间 B 不新增命中，窗口释放后到达 A。
func TestProxyHandlerRPMDoesNotSkipSelectedPlatform(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(os.Stderr)

	rec := &hitRecorder{}
	a := newUpstream(t, "A", rec, http.StatusOK)
	b := newUpstream(t, "B", rec, http.StatusOK)
	cfg := rrConfig(map[string]config.Platform{
		"a": {BaseURL: a.URL, APIKey: "sk-a", RPM: 1},
		"b": {BaseURL: b.URL, APIKey: "sk-b"},
	}, map[string][]string{"m": {"a", "b"}})
	// 可注入的短窗口（80ms），禁止依赖默认的 60s 窗口
	registry := limiter.NewRegistry(80 * time.Millisecond)
	registry.SetLimits(map[string]int{"a": 1})
	h := NewProxyHandler(matcher.NewMatcher(cfg), registry, nil)

	// 前两次请求依次选择 A、B
	for i := 0; i < 2; i++ {
		if w := rrPost(t, h, "/v1/chat/completions", "m", "client-key"); w.Code != http.StatusOK {
			t.Fatalf("请求 %d：期望 200，实际 %d", i+1, w.Code)
		}
	}
	if got := rec.snapshot(); !slices.Equal(got, []string{"A", "B"}) {
		t.Fatalf("前两次请求应依次选择 A、B，实际 %v", got)
	}

	// 第三次轮回到 A，但 A 本窗口额度已用尽：在 goroutine 中发出，
	// 等待期间断言上游没有收到 B 的新命中；窗口释放后第三次请求到达 A。
	done := make(chan int, 1)
	go func() {
		done <- rrPost(t, h, "/v1/chat/completions", "m", "client-key").Code
	}()

	deadline := time.Now().Add(2 * time.Second)
	for {
		if n := rec.count("B"); n > 1 {
			t.Fatalf("限流等待期间不得跳到 B，B 已有 %d 次命中", n)
		}
		select {
		case code := <-done:
			if code != http.StatusOK {
				t.Fatalf("期望 200，实际 %d", code)
			}
			if got := rec.snapshot(); !slices.Equal(got, []string{"A", "B", "A"}) {
				t.Errorf("第三次请求应到达 A，实际 %v", got)
			}
			return
		default:
		}
		if time.Now().After(deadline) {
			t.Fatal("第三次请求 2s 内未完成：限流槽位释放后应到达 A")
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// TestNewProxyHandlerNilLimiterStaysNil 验证 registry 为 nil 时
// h.limiters 是接口零值（nil），而不是装着 typed-nil 指针的非 nil 接口；
// 普通请求不申请限流槽位且能正常完成。
func TestNewProxyHandlerNilLimiterStaysNil(t *testing.T) {
	rec := &hitRecorder{}
	up := newUpstream(t, "up", rec, http.StatusOK)
	cfg := rrConfig(map[string]config.Platform{
		// RPM 已配置：有限流器时本应申请槽位，现在 registry 为 nil 则完全不申请。
		"up": {BaseURL: up.URL, APIKey: "sk-upstream", RPM: 5},
	}, map[string][]string{"m": {"up"}})
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	// 若把 typed-nil 的 *limiter.Registry 直接装入接口，
	// h.limiters == nil 将恒为 false，且调用其方法会 panic——构造函数必须显式判 nil。
	if h.limiters != nil {
		t.Fatalf("NewProxyHandler(m, nil, nil) 后 limiters 应为 nil 接口值，实际 %T", h.limiters)
	}
	if h.rotator == nil {
		t.Fatal("rotator 传 nil 时应在构造函数内部创建新实例")
	}

	// 普通请求正常完成（不申请限流槽位）
	if w := rrPost(t, h, "/v1/chat/completions", "m", "client-key"); w.Code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", w.Code)
	}
	if got := rec.snapshot(); !slices.Equal(got, []string{"up"}) {
		t.Errorf("上游应收到 1 个请求，实际 %v", got)
	}
}

// TestProxyHandlerLogsAllNon2xxResponses 验证本地 400/401/404 与上游 429/500
// 的每次最终非 2xx 响应各产生一行失败日志，且行内包含协议、模型、platform 与状态码。
func TestProxyHandlerLogsAllNon2xxResponses(t *testing.T) {
	buf, restore := captureLog(t)
	defer restore()

	// 不配 [default].platform：未配置的模型直接 404（否则落到默认平台 up → 429）
	h, _ := newQuotaTestHandler(t, http.StatusTooManyRequests, func(baseURL string) *config.Config {
		return &config.Config{
			AllowedKeys: []string{"client-key"},
			Platforms: map[string]config.Platform{
				"up": {BaseURL: baseURL, APIKey: "sk-upstream", RPM: 60},
			},
			Models: map[string][]string{"m": {"up"}},
		}
	})

	// 本地 400：body 解析失败
	bad := httptest.NewRequest(http.MethodPost, "/v1/chat/completions", bytes.NewBufferString(`{invalid json`))
	bad.Header.Set("Authorization", "Bearer client-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, bad)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("期望 400，实际 %d", w.Code)
	}

	// 本地 401：缺 key
	noauth := newAuthorizedRequest("/v1/chat/completions", "m")
	noauth.Header.Del("Authorization")
	w = httptest.NewRecorder()
	h.ServeHTTP(w, noauth)
	if w.Code != http.StatusUnauthorized {
		t.Fatalf("期望 401，实际 %d", w.Code)
	}

	// 本地 404：模型未配置
	w = rrPost(t, h, "/v1/chat/completions", "not-configured", "client-key")
	if w.Code != http.StatusNotFound {
		t.Fatalf("期望 404，实际 %d", w.Code)
	}

	// 上游 429
	w = rrPost(t, h, "/v1/chat/completions", "m", "client-key")
	if w.Code != http.StatusTooManyRequests {
		t.Fatalf("上游 429 应原样透传，实际 %d", w.Code)
	}

	// 上游 500（换一个新 handler，上游状态改为 500）
	h500, _ := newQuotaTestHandler(t, http.StatusInternalServerError, func(baseURL string) *config.Config {
		return &config.Config{
			AllowedKeys: []string{"client-key"},
			Platforms: map[string]config.Platform{
				"up": {BaseURL: baseURL, APIKey: "sk-upstream", RPM: 60},
			},
			Models: map[string][]string{"m": {"up"}},
		}
	})
	w = rrPost(t, h500, "/v1/chat/completions", "m", "client-key")
	if w.Code != http.StatusInternalServerError {
		t.Fatalf("上游 500 应原样透传，实际 %d", w.Code)
	}

	out := buf.String()
	if n := strings.Count(out, "proxy request failed"); n != 5 {
		t.Fatalf("应产生 5 行失败日志，实际 %d 行:\n%s", n, out)
	}
	for _, want := range []string{
		"protocol=openai endpoint=/v1/chat/completions model=m platform=up status=429",
		"protocol=openai endpoint=/v1/chat/completions model=m platform=up status=500",
		"status=400", "status=401", "status=404",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("失败日志应包含 %q，实际:\n%s", want, out)
		}
	}
}

// TestProxyHandlerDoesNotLogSuccessfulResponse 验证 200 响应不产生失败日志。
func TestProxyHandlerDoesNotLogSuccessfulResponse(t *testing.T) {
	buf, restore := captureLog(t)
	defer restore()

	h, _ := newQuotaTestHandler(t, http.StatusOK, func(baseURL string) *config.Config {
		return &config.Config{
			AllowedKeys: []string{"client-key"},
			Platforms: map[string]config.Platform{
				"up": {BaseURL: baseURL, APIKey: "sk-upstream", RPM: 60},
			},
			Models: map[string][]string{"m": {"up"}},
		}
	})

	w := rrPost(t, h, "/v1/chat/completions", "m", "client-key")
	if w.Code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", w.Code)
	}
	if n := strings.Count(buf.String(), "proxy request failed"); n != 0 {
		t.Errorf("200 响应不应产生失败日志，实际 %d 行:\n%s", n, buf.String())
	}
}

// TestProxyHandlerLogsTransportErrorWithPlatform 验证上游连接失败时
// 响应为 502，失败日志包含底层错误与 platform ID。
func TestProxyHandlerLogsTransportErrorWithPlatform(t *testing.T) {
	buf, restore := captureLog(t)
	defer restore()

	dead := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {}))
	deadURL := dead.URL
	dead.Close()

	cfg := rrConfig(map[string]config.Platform{
		"up": {BaseURL: deadURL, APIKey: "sk-up"},
	}, map[string][]string{"m": {"up"}})
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	w := rrPost(t, h, "/v1/chat/completions", "m", "client-key")
	if w.Code != http.StatusBadGateway {
		t.Fatalf("连接失败应返回 502，实际 %d", w.Code)
	}
	out := buf.String()
	if !strings.Contains(out, "proxy request failed") {
		t.Fatalf("连接失败应产生失败日志，实际：%s", out)
	}
	if !strings.Contains(out, "status=502") {
		t.Errorf("失败日志应包含 status=502，实际：%s", out)
	}
	if !strings.Contains(out, "platform=up") {
		t.Errorf("失败日志应包含 platform=up，实际：%s", out)
	}
	if !strings.Contains(out, "error=") {
		t.Errorf("失败日志应包含底层 error=，实际：%s", out)
	}
}

// TestProxyHandlerLogsStreamingErrorWithPlatform 验证上游先发送 200 响应头
// 和部分正文再中断连接时，ReverseProxy.ErrorLog 输出带 protocol/model/platform
// 前缀的上游错误日志；客户端拿到的是已发出去的部分正文（无法改写状态码），
// 且不得触发重试。
func TestProxyHandlerLogsStreamingErrorWithPlatform(t *testing.T) {
	buf, restore := captureLog(t)
	defer restore()

	var hits int32
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&hits, 1)
		hj, ok := w.(http.Hijacker)
		if !ok {
			http.Error(w, "cannot hijack", http.StatusInternalServerError)
			return
		}
		conn, rw, err := hj.Hijack()
		if err != nil {
			http.Error(w, "hijack failed", http.StatusInternalServerError)
			return
		}
		defer conn.Close()
		// 手写 200 响应头与一段 chunked 正文后**不补结尾 chunk** 就断开：
		// 客户端（代理的 transport）读到 200 头 + 部分正文后遭遇 unexpected EOF，
		// 模拟流式响应中途断开的真实形态。
		_, _ = rw.Write([]byte("HTTP/1.1 200 OK\r\n" +
			"Content-Type: application/x-ndjson\r\n" +
			"Transfer-Encoding: chunked\r\n\r\n" +
			"0e\r\ndata: partial\n\r\n"))
		_ = rw.Flush()
		time.Sleep(50 * time.Millisecond) // 确保数据先于连接关闭到达对端
		conn.Close()
	}))
	defer upstream.Close()

	cfg := rrConfig(map[string]config.Platform{
		"up": {BaseURL: upstream.URL, APIKey: "sk-up"},
	}, map[string][]string{"m": {"up"}})
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	w := rrPost(t, h, "/v1/chat/completions", "m", "client-key")
	if w.Code != http.StatusOK {
		t.Fatalf("上游已发 200 响应头，客户端仍应看到 200，实际 %d", w.Code)
	}

	out := buf.String()
	if !strings.Contains(out, "proxy upstream error") {
		t.Fatalf("流式中断应经 ErrorLog 输出 'proxy upstream error'，实际：%s", out)
	}
	if !strings.Contains(out, "model=m") || !strings.Contains(out, "platform=up") {
		t.Errorf("ErrorLog 前缀应包含 model 与 platform，实际：%s", out)
	}
	if !strings.Contains(out, "endpoint=/v1/chat/completions") {
		t.Errorf("ErrorLog 前缀应包含 endpoint=/v1/chat/completions，实际：%s", out)
	}
	if n := atomic.LoadInt32(&hits); n != 1 {
		t.Errorf("不得触发重试，上游应只收到 1 个请求，实际 %d", n)
	}
}

// TestProxyHandlerLogsUnknownPath 验证未知路径的 404 也产生失败日志，
// 字段为 protocol=- endpoint=/v1/embeddings model=- platform=- status=404。
func TestProxyHandlerLogsUnknownPath(t *testing.T) {
	buf, restore := captureLog(t)
	defer restore()

	h := NewProxyHandler(matcher.NewMatcher(rrConfig(nil, nil)), nil, nil)

	w := rrPost(t, h, "/v1/embeddings", "m", "client-key")
	if w.Code != http.StatusNotFound {
		t.Fatalf("未知路径应返回 404，实际 %d", w.Code)
	}
	out := buf.String()
	if !strings.Contains(out, "proxy request failed: protocol=- endpoint=/v1/embeddings model=- platform=- status=404") {
		t.Errorf("未知路径的 404 日志应为 protocol=- endpoint=/v1/embeddings model=- platform=- status=404，实际：%s", out)
	}
}

// TestProxyHandlerLogsEndpointPath 验证失败日志记录客户端请求的原始路径：
// /v1/responses 与 /v1/alpha/search 同属 responses 协议，
// 日志里的 endpoint 必须能把这两个端点区分开。
func TestProxyHandlerLogsEndpointPath(t *testing.T) {
	buf, restore := captureLog(t)
	defer restore()

	up := newUpstream(t, "up", &hitRecorder{}, http.StatusServiceUnavailable)
	cfg := rrConfig(map[string]config.Platform{
		"up": {BaseURL: up.URL, APIKey: "sk-up"},
	}, map[string][]string{"m": {"up"}})
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	rrPost(t, h, "/v1/responses", "m", "client-key")
	out := buf.String()
	if !strings.Contains(out, "protocol=responses endpoint=/v1/responses") {
		t.Errorf("失败日志应包含 protocol=responses endpoint=/v1/responses，实际：%s", out)
	}

	buf.Reset()
	rrPost(t, h, "/v1/alpha/search", "m", "client-key")
	out = buf.String()
	if !strings.Contains(out, "protocol=responses endpoint=/v1/alpha/search") {
		t.Errorf("失败日志应包含 protocol=responses endpoint=/v1/alpha/search，实际：%s", out)
	}
}

// TestProxyHandlerLimiterErrorReturns503AndLogs 验证限流器返回非取消类错误时，
// 响应为 503 + OpenAI 风格错误体，失败日志包含 status=503 与 error="boom"，
// 且不得留下空 200。
func TestProxyHandlerLimiterErrorReturns503AndLogs(t *testing.T) {
	buf, restore := captureLog(t)
	defer restore()

	up := newUpstream(t, "up", &hitRecorder{}, http.StatusOK)
	fake := &fakeLimiter{err: errors.New("boom")}
	cfg := rrConfig(map[string]config.Platform{
		"up": {BaseURL: up.URL, APIKey: "sk-up", RPM: 1},
	}, map[string][]string{"m": {"up"}})
	h := &ProxyHandler{limiters: fake, rotator: routing.NewRegistry()}
	h.matcher.Store(matcher.NewMatcher(cfg))

	w := rrPost(t, h, "/v1/chat/completions", "m", "client-key")
	if w.Code != http.StatusServiceUnavailable {
		t.Fatalf("限流器错误应返回 503，实际 %d", w.Code)
	}
	body := w.Body.String()
	if !strings.Contains(body, "boom") {
		t.Errorf("503 响应体应为 OpenAI 风格错误且包含 boom，实际：%s", body)
	}
	if !strings.Contains(body, "\"error\"") {
		t.Errorf("503 响应体应为 OpenAI 风格 {\"error\":{...}}，实际：%s", body)
	}
	out := buf.String()
	if !strings.Contains(out, "proxy request failed") {
		t.Fatalf("503 应产生失败日志，实际：%s", out)
	}
	if !strings.Contains(out, "status=503") {
		t.Errorf("失败日志应包含 status=503，实际：%s", out)
	}
	if !strings.Contains(out, "error=\"boom\"") {
		t.Errorf("失败日志应包含 error=\"boom\"，实际：%s", out)
	}
	if fake.acquires != 1 || fake.platformID != "up" || fake.rpm != 1 {
		t.Errorf("限流器 Acquire 参数应为 (up, 1)，实际 (%s, %d) 共 %d 次", fake.platformID, fake.rpm, fake.acquires)
	}
}

// TestProxyHandlerLimiterCancellationDoesNotWriteFailureResponse 验证限流器
// 返回 context.Canceled（客户端排队期间断开）时：handler 不做任何显式响应写入
// （不写 HTTP 响应，Go server 的隐式空响应不在本测试范围内），只记录一条
// 包含 canceled 的取消事件，不产生 proxy request failed 失败行。
func TestProxyHandlerLimiterCancellationDoesNotWriteFailureResponse(t *testing.T) {
	buf, restore := captureLog(t)
	defer restore()

	up := newUpstream(t, "up", &hitRecorder{}, http.StatusOK)
	fake := &fakeLimiter{err: context.Canceled}
	cfg := rrConfig(map[string]config.Platform{
		"up": {BaseURL: up.URL, APIKey: "sk-up", RPM: 1},
	}, map[string][]string{"m": {"up"}})
	h := &ProxyHandler{limiters: fake, rotator: routing.NewRegistry()}
	h.matcher.Store(matcher.NewMatcher(cfg))

	rec := &recordingWriter{ResponseRecorder: httptest.NewRecorder()}
	req := newAuthorizedRequest("/v1/chat/completions", "m")
	h.ServeHTTP(rec, req)

	if rec.wroteAnything() {
		t.Errorf("取消时 handler 不应写任何 HTTP 响应（显式 WriteHeader/Write 均不得发生），实际：header=%v body=%q",
			rec.headerWritten, rec.ResponseRecorder.Body.String())
	}
	out := buf.String()
	if n := strings.Count(out, "canceled"); n != 1 {
		t.Errorf("应记录一条包含 canceled 的取消事件（共 1 处），实际 %d 处：%s", n, out)
	}
	if strings.Contains(out, "proxy request failed") {
		t.Errorf("取消不得产生 proxy request failed 失败行，实际：%s", out)
	}
}

// TestProxyHandlerListModelsJoinsPlatformIDs 验证多平台模型的 owned_by
// 是全部候选平台 ID 的逗号连接，单平台模型不变。
func TestProxyHandlerListModelsJoinsPlatformIDs(t *testing.T) {
	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			"agnes":    {BaseURL: "https://api.agnes.example", APIKey: "sk-1"},
			"agnes-01": {BaseURL: "https://api01.agnes.example", APIKey: "sk-2"},
			"agnes-02": {BaseURL: "https://api02.agnes.example", APIKey: "sk-3"},
			"single":   {BaseURL: "https://api.single.example", APIKey: "sk-4"},
		},
		Models: map[string][]string{
			"agnes-large": {"agnes", "agnes-01", "agnes-02"},
			"agnes-solo":  {"single"},
		},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	req := httptest.NewRequest(http.MethodGet, "/v1/models", nil)
	req.Header.Set("Authorization", "Bearer client-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)
	if w.Code != http.StatusOK {
		t.Fatalf("期望 200，实际 %d", w.Code)
	}

	var resp struct {
		Data []struct {
			ID      string `json:"id"`
			OwnedBy string `json:"owned_by"`
		} `json:"data"`
	}
	if err := json.NewDecoder(w.Body).Decode(&resp); err != nil {
		t.Fatalf("响应解码失败：%v", err)
	}
	owned := map[string]string{}
	for _, m := range resp.Data {
		owned[m.ID] = m.OwnedBy
	}
	if got := owned["agnes-large"]; got != "agnes,agnes-01,agnes-02" {
		t.Errorf("多平台模型 owned_by 应为 agnes,agnes-01,agnes-02，实际 %q", got)
	}
	if got := owned["agnes-solo"]; got != "single" {
		t.Errorf("单平台模型 owned_by 应不变，实际 %q", got)
	}
}

// recvUpstream 在超时内取回捕获到的上游请求。
// 出站长度不对时上游可能一直不返回（读 body 等不到结尾），
// 直接阻塞在 channel 接收上会让整包测试挂到全局超时——
// 表现为「超时 FAIL」而不是一条清晰的断言失败，排障成本很高。
func recvUpstream[T any](t *testing.T, ch <-chan T) T {
	t.Helper()
	select {
	case v := <-ch:
		return v
	case <-time.After(5 * time.Second):
		t.Fatalf("timed out waiting for the upstream request")
		var zero T
		return zero
	}
}

// TestProxyHandler_RewritesModelByPlatformAlias 验证命中平台别名表时，
// 出站请求体顶层 model 被改写成上游真名，其余字段原样保留。
func TestProxyHandler_RewritesModelByPlatformAlias(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

	type captured struct {
		body          string
		contentLength int64
		headerCL      string
		transferEnc   []string
	}
	capturedCh := make(chan captured, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		capturedCh <- captured{
			body:          string(b),
			contentLength: r.ContentLength,
			headerCL:      r.Header.Get("Content-Length"),
			transferEnc:   r.TransferEncoding,
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			"intern-ai": {
				BaseURL: upstream.URL,
				APIKey:  "sk-upstream",
				ModelAliases: map[string]string{
					"deepseek-flash": "deepseek-v4.1-flash-1017",
				},
			},
		},
		Models: map[string][]string{
			"deepseek-flash": {"intern-ai"},
		},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	body := `{"model":"deepseek-flash","stream":true,"note":"a, b"}`
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
	}

	got := recvUpstream(t, capturedCh)
	wantBody := `{"model":"deepseek-v4.1-flash-1017","stream":true,"note":"a, b"}`
	if got.body != wantBody {
		t.Errorf("expected upstream body %q, got %q", wantBody, got.body)
	}
	if got.contentLength != int64(len(wantBody)) {
		t.Errorf("expected ContentLength %d, got %d", len(wantBody), got.contentLength)
	}
	if got.headerCL != strconv.Itoa(len(wantBody)) {
		t.Errorf("expected Content-Length header %q, got %q", strconv.Itoa(len(wantBody)), got.headerCL)
	}
	if len(got.transferEnc) != 0 {
		t.Errorf("expected no Transfer-Encoding upstream, got %v", got.transferEnc)
	}
}

// TestProxyHandler_RewritesModelByPlatformAliasChunked 验证 chunked 入站请求
// 改写后出站仍是定长请求。
//
// 这是 `r.TransferEncoding = nil` 唯一真正生效的场景：Go transport 里
// TransferEncoding 的优先级高于 ContentLength，chunked 入站不清掉它，
// 上游收到的是长度不明的流（headerCL 为空、ContentLength=-1）。
// 少了这一行，客户端用 chunked 发送时上游会挂住。
func TestProxyHandler_RewritesModelByPlatformAliasChunked(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

	type captured struct {
		body          string
		contentLength int64
		headerCL      string
		transferEnc   []string
	}
	capturedCh := make(chan captured, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		capturedCh <- captured{
			body:          string(b),
			contentLength: r.ContentLength,
			headerCL:      r.Header.Get("Content-Length"),
			transferEnc:   r.TransferEncoding,
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			"intern-ai": {
				BaseURL: upstream.URL,
				APIKey:  "sk-upstream",
				ModelAliases: map[string]string{
					"deepseek-flash": "deepseek-v4.1-flash-1017",
				},
			},
		},
		Models: map[string][]string{
			"deepseek-flash": {"intern-ai"},
		},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	body := `{"model":"deepseek-flash","stream":true}`
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(body))
	// 模拟 chunked 入站：长度未知，传输编码为 chunked。
	req.ContentLength = -1
	req.TransferEncoding = []string{"chunked"}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
	}

	got := recvUpstream(t, capturedCh)
	wantBody := `{"model":"deepseek-v4.1-flash-1017","stream":true}`
	if got.body != wantBody {
		t.Errorf("expected upstream body %q, got %q", wantBody, got.body)
	}
	if got.contentLength != int64(len(wantBody)) {
		t.Errorf("expected ContentLength %d, got %d", len(wantBody), got.contentLength)
	}
	if got.headerCL != strconv.Itoa(len(wantBody)) {
		t.Errorf("expected Content-Length header %q, got %q", strconv.Itoa(len(wantBody)), got.headerCL)
	}
	if len(got.transferEnc) != 0 {
		t.Errorf("expected no Transfer-Encoding upstream, got %v", got.transferEnc)
	}
}

// TestProxyHandler_AllEndpointsRewriteModel 验证六个已支持端点都做模型名改写。
func TestProxyHandler_AllEndpointsRewriteModel(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

	capturedCh := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		capturedCh <- string(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			"up": {
				BaseURL:      upstream.URL,
				APIKey:       "sk-upstream",
				ModelAliases: map[string]string{"model-a": "upstream-model"},
			},
		},
		Models: map[string][]string{"model-a": {"up"}},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	paths := []string{
		"/v1/responses",
		"/v1/responses/input_tokens",
		"/v1/alpha/search",
		"/v1/chat/completions",
		"/v1/messages",
		"/v1/messages/count_tokens",
	}
	for _, path := range paths {
		t.Run(path, func(t *testing.T) {
			req := httptest.NewRequest(http.MethodPost, path, bytes.NewBufferString(`{"model":"model-a"}`))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer client-key")
			w := httptest.NewRecorder()
			h.ServeHTTP(w, req)

			if w.Code != http.StatusOK {
				t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
			}
			got := recvUpstream(t, capturedCh)
			if !strings.Contains(got, `"model":"upstream-model"`) {
				t.Errorf("expected upstream model rewritten, got %q", got)
			}
		})
	}
}

// TestProxyHandler_NoAliasLeavesBodyUntouched 验证未配别名时，
// 上游收到的 body 与入站 body 逐字节相同（现有配置行为不变）。
func TestProxyHandler_NoAliasLeavesBodyUntouched(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

	capturedCh := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		capturedCh <- string(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			"up": {BaseURL: upstream.URL, APIKey: "sk-upstream"},
		},
		Models: map[string][]string{"model-a": {"up"}},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	body := "{\n  \"model\": \"model-a\",\n  \"x\": 1\n}"
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	got := recvUpstream(t, capturedCh)
	if got != body {
		t.Errorf("expected body unchanged %q, got %q", body, got)
	}
}

// TestProxyHandler_AliasMissLeavesBodyUntouched 验证别名表未命中该模型名时，
// 上游收到的 body 与入站 body 逐字节相同。
func TestProxyHandler_AliasMissLeavesBodyUntouched(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

	capturedCh := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		capturedCh <- string(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			"up": {
				BaseURL:      upstream.URL,
				APIKey:       "sk-upstream",
				ModelAliases: map[string]string{"other-model": "upstream-model"},
			},
		},
		Models: map[string][]string{"model-a": {"up"}},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	body := `{"model":"model-a","x":1}`
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	got := recvUpstream(t, capturedCh)
	if got != body {
		t.Errorf("expected body unchanged %q, got %q", body, got)
	}
}

// TestProxyHandler_AliasAppliesOnDefaultPlatform 验证走 [default].platform 兜底、
// 模型不在 [models] 里的请求同样会被改写——这是平台级别名表相对
// 「别名写在 [models] 里」方案多出来的能力。
func TestProxyHandler_AliasAppliesOnDefaultPlatform(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

	capturedCh := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		capturedCh <- string(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Default:     config.DefaultConfig{Platform: "up"},
		Platforms: map[string]config.Platform{
			"up": {
				BaseURL:      upstream.URL,
				APIKey:       "sk-upstream",
				ModelAliases: map[string]string{"unlisted-model": "upstream-model"},
			},
		},
		Models: map[string][]string{},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(`{"model":"unlisted-model"}`))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	got := recvUpstream(t, capturedCh)
	if !strings.Contains(got, `"model":"upstream-model"`) {
		t.Errorf("expected upstream model rewritten on default platform, got %q", got)
	}
}

// TestProxyHandler_AliasAppliesToDuplicateModelKey 验证重复 model 键时，
// 别名查找与改写目标指向同一个键：别名查找用 json.Unmarshal（最后一个生效值，
// null 被忽略），改写目标必须与之一致，否则上游仍看到客户端别名、改写形同虚设。
func TestProxyHandler_AliasAppliesToDuplicateModelKey(t *testing.T) {
	log.SetOutput(io.Discard)
	defer log.SetOutput(io.Discard)

	capturedCh := make(chan string, 1)
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		capturedCh <- string(b)
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte(`{"ok":true}`))
	}))
	defer upstream.Close()

	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			"up": {
				BaseURL:      upstream.URL,
				APIKey:       "sk-upstream",
				ModelAliases: map[string]string{"model-a": "upstream-model"},
			},
		},
		Models: map[string][]string{"model-a": {"up"}},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	// 最后一个 model 是 null：json.Unmarshal 忽略它，model 名仍是 "model-a"。
	body := `{"model":"model-a","model":null,"x":1}`
	req := httptest.NewRequest(http.MethodPost, "/v1/responses", bytes.NewBufferString(body))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-key")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d (%s)", w.Code, w.Body.String())
	}
	got := recvUpstream(t, capturedCh)

	// 上游侧按同一套语义解析（最后一个非 null 生效）必须看到上游真名。
	var parsed struct {
		Model string `json:"model"`
	}
	if err := json.Unmarshal([]byte(got), &parsed); err != nil {
		t.Fatalf("upstream body decode failed: %v (body %q)", err, got)
	}
	if parsed.Model != "upstream-model" {
		t.Errorf("expected upstream model %q, got %q (body %q)", "upstream-model", parsed.Model, got)
	}
}

// TestProxyHandlerLogsFinalStatusAfterInformationalResponse 验证上游先回
// 100 Continue 再回 429 时，失败日志记的是最终状态 429。
//
// 复现场景：客户端带 Expect: 100-continue，代理把它透传给上游；
// 上游先发 100 Continue（1xx 中间响应），ReverseProxy 把它转发给客户端时
// 会先调一次 WriteHeader(100)，随后才是真正的最终状态 429。
// 状态记录若按「首次 WriteHeader」取值，429 会被 100 顶掉，
// 失败日志就会记出与客户端实际收到的状态不一致的假状态。
func TestProxyHandlerLogsFinalStatusAfterInformationalResponse(t *testing.T) {
	buf, restore := captureLog(t)
	defer restore()

	// 上游：先写 1xx 中间响应，再写最终状态 429。
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusContinue)
		w.WriteHeader(http.StatusTooManyRequests)
		_, _ = w.Write([]byte(`{"error":"rate limited"}`))
	}))
	defer upstream.Close()

	cfg := &config.Config{
		AllowedKeys: []string{"client-key"},
		Platforms: map[string]config.Platform{
			"up": {BaseURL: upstream.URL, APIKey: "sk-upstream", RPM: 60},
		},
		Models: map[string][]string{"m": {"up"}},
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)

	// 用真实 HTTP 服务器承载代理：httptest.ResponseRecorder 只认第一次
	// WriteHeader，表达不了「1xx 中间响应 + 最终响应」的序列。
	proxy := httptest.NewServer(h)
	defer proxy.Close()

	req, err := http.NewRequest(http.MethodPost, proxy.URL+"/v1/chat/completions",
		bytes.NewBufferString(`{"model":"m"}`))
	if err != nil {
		t.Fatalf("构造请求失败：%v", err)
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer client-key")
	req.Header.Set("Expect", "100-continue")

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("请求失败：%v", err)
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusTooManyRequests {
		t.Fatalf("客户端应收到上游的最终状态 429，实际 %d", resp.StatusCode)
	}

	out := buf.String()
	if !strings.Contains(out, "status=429") {
		t.Errorf("失败日志应记录最终状态 429，实际：\n%s", out)
	}
	if strings.Contains(out, "status=100") {
		t.Errorf("失败日志不应记录 1xx 中间响应，实际：\n%s", out)
	}
}
