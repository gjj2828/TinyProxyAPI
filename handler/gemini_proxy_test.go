package handler

import (
	"bufio"
	"errors"
	"github.com/gjj2828/TinyProxyAPI/config"
	"github.com/gjj2828/TinyProxyAPI/limiter"
	"github.com/gjj2828/TinyProxyAPI/matcher"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
)

func TestGeminiProxyForward(t *testing.T) {
	var upstreamHost string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.URL.RequestURI() != "/relay/v1beta/models/real:generateContent?alt=sse" || string(b) != `{"nested":{"model":"fast"}}` || r.Host != upstreamHost || len(r.Header.Values("x-goog-api-key")) != 1 || r.Header.Get("x-goog-api-key") != "up-key" || len(r.Header.Values("Authorization")) != 0 || len(r.Header.Values("x-api-key")) != 0 {
			t.Errorf("unexpected upstream request: %s %s %v", r.URL.RequestURI(), b, r.Header)
		}
	}))
	defer upstream.Close()
	u, err := url.Parse(upstream.URL)
	if err != nil {
		t.Fatal(err)
	}
	upstreamHost = u.Host
	cfg := rrConfig(map[string]config.Platform{"p": {BaseURL: upstream.URL + "/relay", APIKey: "up-key", ModelAliases: map[string]string{"fast": "real"}}}, map[string][]string{"fast": {"p"}})
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)
	r := httptest.NewRequest("POST", "/v1beta/models/fast:generateContent?key=client-key&alt=sse", strings.NewReader(`{"nested":{"model":"fast"}}`))
	r.Header.Set("Authorization", "Bearer bad")
	r.Header.Set("x-api-key", "bad")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("got %d: %s", w.Code, w.Body.String())
	}
}
func TestGeminiProxyStream(t *testing.T) {
	canceled := make(chan struct{})
	release := make(chan struct{})
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		io.WriteString(w, "data: 1\n\n")
		w.(http.Flusher).Flush()
		select {
		case <-r.Context().Done():
			close(canceled)
		case <-release:
		}
	}))
	defer upstream.Close()
	defer close(release)
	cfg := rrConfig(map[string]config.Platform{"p": {BaseURL: upstream.URL, APIKey: "up-key"}}, map[string][]string{"fast": {"p"}})
	proxy := httptest.NewServer(NewProxyHandler(matcher.NewMatcher(cfg), nil, nil))
	defer proxy.Close()
	req, _ := http.NewRequest("POST", proxy.URL+"/v1beta/models/fast:streamGenerateContent?alt=sse", strings.NewReader("{}"))
	req.Header.Set("x-goog-api-key", "client-key")
	client := &http.Client{Timeout: 3 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	reader := bufio.NewReader(resp.Body)
	a, err := reader.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	b, err := reader.ReadString('\n')
	if err != nil {
		t.Fatal(err)
	}
	if a+b != "data: 1\n\n" {
		t.Fatalf("event %q", a+b)
	}
	resp.Body.Close()
	select {
	case <-canceled:
	case <-time.After(3 * time.Second):
		t.Fatal("upstream not canceled")
	}
}

func TestGeminiProxyOperations(t *testing.T) {
	for _, tc := range []struct {
		version, action, body string
		query                 bool
	}{
		{"v1", "generateContent", `{"nested":{"model":"fast"}}`, false},
		{"v1beta", "countTokens", "not json", true},
		{"v1", "embedContent", "raw", false},
		{"v1beta", "future2", "raw", true},
	} {
		t.Run(tc.version+tc.action, func(t *testing.T) {
			var up *httptest.Server
			up = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				if string(b) != tc.body || r.URL.Path != "/"+tc.version+"/models/fast:"+tc.action || r.Header.Get("x-goog-api-key") != "up-key" || len(r.Header.Values("x-goog-api-key")) != 1 || len(r.Header.Values("Authorization")) != 0 || len(r.Header.Values("x-api-key")) != 0 || r.Host != strings.TrimPrefix(up.URL, "http://") {
					t.Errorf("unexpected %s %q %v", r.URL.Path, b, r.Header)
				}
			}))
			defer up.Close()
			cfg := rrConfig(map[string]config.Platform{"p": {BaseURL: up.URL, APIKey: "up-key"}}, map[string][]string{"fast": {"p"}})
			h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)
			uri := "/" + tc.version + "/models/fast:" + tc.action
			if tc.query {
				uri += "?key=client-key"
			}
			r := httptest.NewRequest("POST", uri, strings.NewReader(tc.body))
			r.Header.Set("Authorization", "Bearer bad")
			r.Header.Set("x-api-key", "bad")
			if !tc.query {
				r.Header.Set("x-goog-api-key", "client-key")
			}
			w := httptest.NewRecorder()
			h.ServeHTTP(w, r)
			if w.Code != 200 {
				t.Fatalf("%d %s", w.Code, w.Body)
			}
		})
	}
}
func TestGeminiProxyLocalError(t *testing.T) {
	cfg := rrConfig(map[string]config.Platform{"p": {BaseURL: "https://relay.example?key=up-key", APIKey: "up-key"}}, map[string][]string{"fast": {"p"}})
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)
	for _, tc := range []struct {
		method, uri, key string
		code             int
	}{{"POST", "/v1/models/fast:generateContent", "client-key", 500}, {"POST", "/v1/models/fast:generateContent", "", 401}, {"GET", "/v1/models/fast:generateContent", "client-key", 404}, {"POST", "/v1/models/fast", "client-key", 404}} {
		r := httptest.NewRequest(tc.method, tc.uri, nil)
		if tc.key != "" {
			r.Header.Set("x-goog-api-key", tc.key)
		}
		w := httptest.NewRecorder()
		h.ServeHTTP(w, r)
		if w.Code != tc.code {
			t.Errorf("%s: %d %s", tc.uri, w.Code, w.Body)
		}
		if strings.Contains(w.Body.String(), "relay.example") || strings.Contains(w.Body.String(), "up-key") {
			t.Fatal("configuration leaked")
		}
	}
}

func gemPost(h *ProxyHandler, path, key string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("POST", path, strings.NewReader("{}"))
	if key != "" {
		r.Header.Set("x-goog-api-key", key)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func TestGeminiProxyRotation(t *testing.T) {
	rec := &hitRecorder{}
	a := newUpstream(t, "a", rec, 200)
	b := newUpstream(t, "b", rec, 200)
	c := newUpstream(t, "c", rec, 200)
	d := newUpstream(t, "d", rec, 200)
	cfg := rrConfig(map[string]config.Platform{"a": {BaseURL: a.URL}, "b": {BaseURL: b.URL}, "c": {BaseURL: c.URL}, "d": {BaseURL: d.URL}}, map[string][]string{"fast": {"c"}})
	cfg.ModelsByProtocol = map[string]map[string][]string{"gemini": {"fast": {"a", "b"}}}
	cfg.Default.Platform = "d"
	cfg.Revision = 1
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)
	if w := gemPost(h, "/v1/models/fast:generateContent", "bad"); w.Code != 401 {
		t.Fatal(w.Code)
	}
	gemRequest(h, "/v1beta/models?key=client-key", "")
	for i, path := range []string{"/v1/models/fast:generateContent", "/v1beta/models/fast:countTokens", "/v1/models/fast:embedContent"} {
		if i == 1 {
			cfg.Revision = 2
			h.Update(matcher.NewMatcher(cfg))
		}
		if w := gemPost(h, path, "client-key"); w.Code != 200 {
			t.Fatal(w.Code)
		}
	}
	if got := strings.Join(rec.snapshot(), ","); got != "a,b,a" {
		t.Fatal(got)
	}
	cfg.ModelsByProtocol = nil
	cfg.Revision++
	h.Update(matcher.NewMatcher(cfg))
	gemPost(h, "/v1/models/fast:future2", "client-key")
	cfg.Models = nil
	cfg.Revision++
	h.Update(matcher.NewMatcher(cfg))
	gemPost(h, "/v1/models/fast:future2", "client-key")
	if got := strings.Join(rec.snapshot(), ","); got != "a,b,a,c,d" {
		t.Fatal(got)
	}
}
func TestGeminiProxyQuota(t *testing.T) {
	rec := &hitRecorder{}
	up := newUpstream(t, "a", rec, 200)
	cfg := rrConfig(map[string]config.Platform{"a": {ID: "a", BaseURL: up.URL, RPM: 2}}, map[string][]string{"fast": {"a"}})
	reg := limiter.NewRegistry(time.Minute)
	h := NewProxyHandler(matcher.NewMatcher(cfg), reg, nil)
	if w := rrPost(t, h, "/v1/chat/completions", "fast", "client-key"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	if w := gemPost(h, "/v1/models/fast:generateContent", "client-key"); w.Code != 200 {
		t.Fatal(w.Code)
	}
	count, queued := reg.Stats("a")
	if count != 2 || queued != 0 {
		t.Fatalf("%d %d", count, queued)
	}
}
func TestGeminiProxyFailure(t *testing.T) {
	for _, code := range []int{429, 500} {
		t.Run(strconv.Itoa(code), func(t *testing.T) {
			rec := &hitRecorder{}
			a := newUpstream(t, "a", rec, code)
			b := newUpstream(t, "b", rec, 200)
			cfg := rrConfig(map[string]config.Platform{"a": {BaseURL: a.URL}, "b": {BaseURL: b.URL}}, map[string][]string{"fast": {"a", "b"}})
			h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)
			w := gemPost(h, "/v1/models/fast:countTokens", "client-key")
			if w.Code != code || w.Body.String() != `{"ok":true}` || rec.count("b") != 0 {
				t.Fatalf("%d %s %v", w.Code, w.Body, rec.snapshot())
			}
		})
	}
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	addr := listener.Addr().String()
	listener.Close()
	cfg := rrConfig(map[string]config.Platform{"a": {ID: "a", BaseURL: "http://" + addr, RPM: 1}}, map[string][]string{"fast": {"a"}})
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)
	h.limiters = &fakeLimiter{err: errors.New("secret")}
	w := gemPost(h, "/v1/models/fast:countTokens", "client-key")
	if w.Code != 503 || !strings.Contains(w.Body.String(), "UNAVAILABLE") || strings.Contains(w.Body.String(), "secret") {
		t.Fatal(w.Code, w.Body)
	}
	h.limiters = nil
	w = gemPost(h, "/v1/models/fast:countTokens", "client-key")
	if w.Code != 502 || !strings.Contains(w.Body.String(), "UNAVAILABLE") {
		t.Fatal(w.Code, w.Body)
	}
}
func TestGeminiProxyLog(t *testing.T) {
	logs, restore := captureLog(t)
	defer restore()
	rec := &hitRecorder{}
	a := newUpstream(t, "a", rec, 500)
	cfg := rrConfig(map[string]config.Platform{"a": {BaseURL: a.URL, APIKey: "up-key"}}, map[string][]string{"fast": {"a"}})
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)
	gemPost(h, "/v1/models/fast:countTokens?key=client-key", "")
	cfg.Platforms["a"] = config.Platform{BaseURL: "https://relay.example?key=up-key"}
	h.Update(matcher.NewMatcher(cfg))
	w := gemPost(h, "/v1/models/fast:countTokens?key=client-key", "")
	line := logs.String()
	if !strings.Contains(line, "protocol=gemini endpoint=/v1/models/fast:countTokens model=fast platform=a status=500") {
		t.Fatal(line)
	}
	if strings.ContainsAny(line, "?") || strings.Contains(line+w.Body.String(), "client-key") || strings.Contains(line+w.Body.String(), "up-key") || strings.Contains(line+w.Body.String(), "relay.example") {
		t.Fatal(line, w.Body)
	}
}

func TestGeminiProxyAliasPerPlatform(t *testing.T) {
	var path string
	up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { path = r.URL.Path }))
	defer up.Close()
	cfg := rrConfig(map[string]config.Platform{"a": {BaseURL: up.URL}, "b": {BaseURL: up.URL, ModelAliases: map[string]string{"fast": "real-b"}}}, map[string][]string{"fast": {"a", "b"}})
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)
	gemPost(h, "/v1/models/fast:generateContent", "client-key")
	gemPost(h, "/v1beta/models/fast:countTokens", "client-key")
	if path != "/v1beta/models/real-b:countTokens" {
		t.Fatal(path)
	}
}
func TestGeminiProxyInvalidTargetNoQuota(t *testing.T) {
	rec := &hitRecorder{}
	up := newUpstream(t, "a", rec, 200)
	limit := &fakeLimiter{}
	cfg := rrConfig(map[string]config.Platform{"a": {ID: "a", BaseURL: up.URL + "?key=up-key", RPM: 1}}, map[string][]string{"fast": {"a"}})
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)
	h.limiters = limit
	w := gemPost(h, "/v1/models/fast:generateContent", "client-key")
	if w.Code != 500 || limit.acquires != 0 || rec.count("a") != 0 {
		t.Fatal(w.Code, limit.acquires, rec.snapshot())
	}
	if w = rrPost(t, h, "/v1/chat/completions", "fast", "client-key"); w.Code != 200 {
		t.Fatal(w.Code, w.Body)
	}
	cfg.Platforms["a"] = config.Platform{ID: "a", BaseURL: up.URL, RPM: 1, ModelAliases: map[string]string{"fast": "bad/path"}}
	h.Update(matcher.NewMatcher(cfg))
	before := limit.acquires
	w = gemPost(h, "/v1/models/fast:generateContent", "client-key")
	if w.Code != 500 || limit.acquires != before {
		t.Fatal(w.Code, limit.acquires)
	}
}

func TestGeminiProxyErrorBoundaries(t *testing.T) {
	cfg := rrConfig(map[string]config.Platform{}, map[string][]string{"missing": {"absent"}})
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)
	limit := &fakeLimiter{}
	h.limiters = limit
	for _, tc := range []struct {
		path, key string
		code      int
	}{{"/v1/models/unknown:generateContent", "client-key", 404}, {"/v1/models/missing:generateContent", "client-key", 404}, {"/v1/models/missing:generateContent?key=client-key", "client-key", 400}, {"/v1/models/missing:generateContent", "bad", 401}} {
		w := gemPost(h, tc.path, tc.key)
		if w.Code != tc.code {
			t.Errorf("%s: %d %s", tc.path, w.Code, w.Body)
		}
	}
	if limit.acquires != 0 {
		t.Fatal(limit.acquires)
	}
}

func TestGeminiProxyLoadedTargetUpdate(t *testing.T) {
	rec := &hitRecorder{}
	up := newUpstream(t, "a", rec, 200)
	path := filepath.Join(t.TempDir(), "config.toml")
	content := "allowed_keys = [\"client-key\"]\n[platforms.a]\nbase_url = \"" + up.URL + "?key=up-key\"\napi_key = \"up-key\"\nrpm = 1\n[models]\nfast = \"a\"\n"
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}
	cfg, err := config.LoadConfig(path)
	if err != nil {
		t.Fatal(err)
	}
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)
	h.Update(matcher.NewMatcher(cfg))
	limit := &fakeLimiter{}
	h.limiters = limit
	gem := gemPost(h, "/v1/models/fast:generateContent", "client-key")
	if gem.Code != 500 || limit.acquires != 0 || rec.count("a") != 0 {
		t.Fatal(gem.Code, limit.acquires, rec.snapshot())
	}
	old := rrPost(t, h, "/v1/chat/completions", "fast", "client-key")
	if old.Code != 200 || limit.acquires != 1 || rec.count("a") != 1 {
		t.Fatal(old.Code, limit.acquires, rec.snapshot())
	}
}
