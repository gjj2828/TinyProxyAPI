package handler

import (
	"bytes"
	"compress/gzip"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/gjj2828/TinyProxyAPI/config"
	"github.com/gjj2828/TinyProxyAPI/matcher"
)

func TestGeminiGzipResponsePreserved(t *testing.T) {
	var compressed bytes.Buffer
	gz := gzip.NewWriter(&compressed)
	_, _ = gz.Write([]byte("compressed response"))
	_ = gz.Close()
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "" {
			t.Errorf("unexpected Accept-Encoding: %q", r.Header.Get("Accept-Encoding"))
		}
		w.Header().Set("Content-Encoding", "gzip")
		_, _ = w.Write(compressed.Bytes())
	}))
	defer upstream.Close()
	cfg := rrConfig(map[string]config.Platform{"p": {BaseURL: upstream.URL, APIKey: "up-key"}}, map[string][]string{"fast": {"p"}})
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)
	r := httptest.NewRequest("POST", "/v1/models/fast:generateContent?key=client-key", strings.NewReader("{}"))
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 || w.Header().Get("Content-Encoding") != "gzip" || !bytes.Equal(w.Body.Bytes(), compressed.Bytes()) {
		t.Fatalf("status=%d encoding=%q body=%x", w.Code, w.Header().Get("Content-Encoding"), w.Body.Bytes())
	}
}

func TestGeminiConnectionCannotRemoveUpstreamKey(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("x-goog-api-key") != "up-key" || r.Header.Get("X-Hop") != "" || r.Header.Get("Connection") != "" || r.URL.RequestURI() != "/relay/v1/models/real:generateContent?alt=sse&x=%2f&x=a+b" {
			t.Errorf("unexpected upstream request: %s %v", r.URL.RequestURI(), r.Header)
		}
		_, _ = io.WriteString(w, "ok")
	}))
	defer upstream.Close()
	cfg := rrConfig(map[string]config.Platform{"p": {BaseURL: upstream.URL + "/relay", APIKey: "up-key", ModelAliases: map[string]string{"fast": "real"}}}, map[string][]string{"fast": {"p"}})
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)
	r := httptest.NewRequest("POST", "/v1/models/fast:generateContent?key=client-key&alt=sse&x=%2f&x=a+b", strings.NewReader("{}"))
	r.Header.Set("Connection", "x-goog-api-key, X-Hop")
	r.Header.Set("X-Hop", "remove")
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	if w.Code != 200 {
		t.Fatalf("status=%d body=%s", w.Code, w.Body)
	}
}
