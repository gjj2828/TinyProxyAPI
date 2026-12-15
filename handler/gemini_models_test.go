package handler

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"

	"github.com/gjj2828/TinyProxyAPI/config"
	"github.com/gjj2828/TinyProxyAPI/matcher"
)

type gemPage struct {
	Models []struct {
		Name        string `json:"name"`
		DisplayName string `json:"displayName"`
	} `json:"models"`
	Next string `json:"nextPageToken"`
}

func gemRequest(h *ProxyHandler, path, header string) *httptest.ResponseRecorder {
	r := httptest.NewRequest("GET", path, nil)
	r.Header.Set("Authorization", "Bearer client-key")
	if header != "" {
		r.Header.Set("x-goog-api-key", header)
	}
	w := httptest.NewRecorder()
	h.ServeHTTP(w, r)
	return w
}
func TestGeminiModelsDispatch(t *testing.T) {
	h := NewProxyHandler(matcher.NewMatcher(rrConfig(nil, map[string][]string{"fast": {"p"}})), nil, nil)
	for _, tc := range []struct {
		path, header string
		code         int
		status       string
	}{{"/v1/models", "client-key", 200, ""}, {"/v1beta/models?key=client-key", "", 200, ""}, {"/v1/models", "bad", 401, "UNAUTHENTICATED"}, {"/v1/models?key=", "", 401, "UNAUTHENTICATED"}, {"/v1/models?%6Bey=%zz", "", 400, "INVALID_ARGUMENT"}} {
		w := gemRequest(h, tc.path, tc.header)
		if w.Code != tc.code {
			t.Errorf("%s: %d %s", tc.path, w.Code, w.Body)
			continue
		}
		if tc.code == 200 {
			var p gemPage
			json.Unmarshal(w.Body.Bytes(), &p)
			if len(p.Models) != 1 || p.Models[0].Name != "models/fast" || p.Models[0].DisplayName != "fast" {
				t.Errorf("%s", w.Body)
			}
		} else if !strings.Contains(w.Body.String(), tc.status) {
			t.Errorf("%s", w.Body)
		}
	}
}
func TestGeminiModelsUnion(t *testing.T) {
	cfg := rrConfig(map[string]config.Platform{"p": {ModelAliases: map[string]string{"fast": "real"}}}, map[string][]string{"fast": {"p"}})
	h := NewProxyHandler(matcher.NewMatcher(cfg), nil, nil)
	w := gemRequest(h, "/v1/models?key=client-key", "")
	var one gemPage
	json.Unmarshal(w.Body.Bytes(), &one)
	if len(one.Models) != 1 || one.Models[0].Name != "models/fast" {
		t.Fatalf("%s", w.Body)
	}
	cfg.ModelsByProtocol = map[string]map[string][]string{"gemini": {"fast": {"p"}}, "anthropic": {"other": {"p"}}, "openai": {"org/m": {"p"}}}
	h.Update(matcher.NewMatcher(cfg))
	var names []string
	token := ""
	for {
		w = gemRequest(h, "/v1/models?key=client-key&pageSize=1&pageToken="+token, "")
		var p gemPage
		json.Unmarshal(w.Body.Bytes(), &p)
		for _, m := range p.Models {
			names = append(names, strings.TrimPrefix(m.Name, "models/"))
		}
		token = p.Next
		if token == "" {
			break
		}
	}
	w = gemRequest(h, "/v1/models", "")
	var open struct {
		Data []struct {
			ID string `json:"id"`
		} `json:"data"`
	}
	json.Unmarshal(w.Body.Bytes(), &open)
	var ids []string
	for _, v := range open.Data {
		ids = append(ids, v.ID)
	}
	slices.Sort(ids)
	if !slices.Equal(names, ids) || !slices.Equal(names, []string{"fast", "org/m", "other"}) {
		t.Fatalf("%v %v", names, ids)
	}
	h.Update(matcher.NewMatcher(rrConfig(nil, nil)))
	w = gemRequest(h, "/v1beta/models?key=client-key", "")
	if strings.TrimSpace(w.Body.String()) != `{"models":[]}` {
		t.Fatal(w.Body)
	}
}
func TestGeminiModelsPaging(t *testing.T) {
	models := map[string][]string{}
	for i := 0; i < 1001; i++ {
		models[fmt.Sprintf("m%04d", i)] = []string{"p"}
	}
	rec := &hitRecorder{}
	upstream := newUpstream(t, "p", rec, http.StatusOK)
	h := NewProxyHandler(matcher.NewMatcher(rrConfig(map[string]config.Platform{"p": {BaseURL: upstream.URL, APIKey: "upstream-key", RPM: 1}}, models)), nil, nil)
	limit := &fakeLimiter{}
	h.limiters = limit
	for _, tc := range []struct {
		q     string
		count int
		next  bool
	}{{"", 50, true}, {"&pageSize=5000", 1000, true}, {"&pageSize=5000&pageToken=1000", 1, false}} {
		w := gemRequest(h, "/v1beta/models?key=client-key"+tc.q, "")
		var p gemPage
		json.Unmarshal(w.Body.Bytes(), &p)
		if w.Code != 200 || len(p.Models) != tc.count || (p.Next != "") != tc.next {
			t.Errorf("%s: %d %s", tc.q, w.Code, w.Body)
		}
	}
	if limit.acquires != 0 {
		t.Fatal(limit.acquires)
	}
	if hits := rec.count("p"); hits != 0 {
		t.Fatalf("列表请求不应访问上游，实际命中 %d 次", hits)
	}
	for _, q := range []string{"pageSize=-1", "pageSize=x", "pageToken=x", "pageToken=1001"} {
		w := gemRequest(h, "/v1beta/models?key=client-key&"+q, "")
		if w.Code != http.StatusBadRequest || !strings.Contains(w.Body.String(), "INVALID_ARGUMENT") {
			t.Errorf("%s: %d %s", q, w.Code, w.Body)
		}
	}
}
