package handler

import (
	"bufio"
	"github.com/gjj2828/TinyProxyAPI/config"
	"github.com/gjj2828/TinyProxyAPI/matcher"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"
)

func TestGeminiProxyForward(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		b, _ := io.ReadAll(r.Body)
		if r.URL.RequestURI() != "/relay/v1beta/models/real:generateContent?alt=sse" || string(b) != `{"nested":{"model":"fast"}}` || r.Header.Get("x-goog-api-key") != "up-key" || r.Header.Get("Authorization") != "" || r.Header.Get("x-api-key") != "" {
			t.Errorf("unexpected upstream request: %s %s %v", r.URL.RequestURI(), b, r.Header)
		}
	}))
	defer upstream.Close()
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
			up := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				b, _ := io.ReadAll(r.Body)
				if string(b) != tc.body || r.URL.Path != "/"+tc.version+"/models/fast:"+tc.action || r.Header.Get("x-goog-api-key") != "up-key" {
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
