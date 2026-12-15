package handler

import (
	"encoding/json"
	"net/http/httptest"
	"testing"
)

func TestGeminiAuthQuery(t *testing.T) {
	r := httptest.NewRequest("GET", "/?alt=sse&%6Bey=client-key&x=%2f&x=a+b", nil)
	w := httptest.NewRecorder()
	raw, ok := authorizeGemini(w, r, []string{"client-key"})
	if !hasGeminiCredential(r) || !ok || raw != "alt=sse&x=%2f&x=a+b" {
		t.Fatalf("query: detected=%v ok=%v raw=%q", hasGeminiCredential(r), ok, raw)
	}
}

func TestGeminiAuthHeader(t *testing.T) {
	r := httptest.NewRequest("GET", "/", nil)
	r.Header.Add("x-goog-api-key", "client-key")
	w := httptest.NewRecorder()
	raw, ok := authorizeGemini(w, r, []string{"client-key"})
	if !ok || raw != "" || w.Body.Len() != 0 {
		t.Fatalf("header: ok=%v raw=%q body=%q", ok, raw, w.Body.String())
	}
}

func TestGeminiAuthReject(t *testing.T) {
	cases := []struct {
		name, query string
		headers     []string
		bearer      bool
		code        int
		status      string
	}{
		{"重复头", "", []string{"client-key", "client-key"}, false, 400, "INVALID_ARGUMENT"},
		{"重复查询", "key=client-key&%6Bey=client-key", nil, false, 400, "INVALID_ARGUMENT"},
		{"头和空查询", "key=", []string{"client-key"}, false, 400, "INVALID_ARGUMENT"},
		{"无效转义", "key=%zz", nil, false, 400, "INVALID_ARGUMENT"},
		{"缺失", "", nil, false, 401, "UNAUTHENTICATED"},
		{"空头", "", []string{""}, false, 401, "UNAUTHENTICATED"},
		{"空查询", "key=", nil, false, 401, "UNAUTHENTICATED"},
		{"错误值", "key=wrong", nil, false, 401, "UNAUTHENTICATED"},
		{"仅Bearer", "", nil, true, 401, "UNAUTHENTICATED"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest("GET", "/?"+tc.query, nil)
			for _, h := range tc.headers {
				r.Header.Add("x-goog-api-key", h)
			}
			if tc.bearer {
				r.Header.Set("Authorization", "Bearer client-key")
			}
			w := httptest.NewRecorder()
			_, ok := authorizeGemini(w, r, []string{"client-key"})
			var body struct {
				Error struct {
					Code   int    `json:"code"`
					Status string `json:"status"`
				} `json:"error"`
			}
			err := json.Unmarshal(w.Body.Bytes(), &body)
			if ok || w.Code != tc.code || body.Error.Code != tc.code || body.Error.Status != tc.status || err != nil {
				t.Fatalf("%s: ok=%v code=%d body=%s err=%v", tc.name, ok, w.Code, w.Body.String(), err)
			}
		})
	}
}
