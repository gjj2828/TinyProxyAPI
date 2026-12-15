package handler

import (
	"encoding/json"
	"net/http"
	"net/url"
	"strings"
)

// hasGeminiCredential 根据凭证的位置识别 Gemini 请求，即使值为空或无效。
func hasGeminiCredential(r *http.Request) bool {
	if len(r.Header.Values("x-goog-api-key")) > 0 {
		return true
	}
	for _, part := range strings.Split(r.URL.RawQuery, "&") {
		name, _, _ := strings.Cut(part, "=")
		decoded, err := url.QueryUnescape(name)
		if err == nil && decoded == "key" {
			return true
		}
	}
	return false
}

func authorizeGemini(w http.ResponseWriter, r *http.Request, allowed []string) (string, bool) {
	headers := r.Header.Values("x-goog-api-key")
	query, err := url.ParseQuery(r.URL.RawQuery)
	keys := query["key"]
	if err != nil || len(headers) > 1 || len(keys) > 1 || (len(headers) > 0 && len(keys) > 0) {
		writeGeminiError(w, http.StatusBadRequest, "invalid api key parameters")
		return "", false
	}
	key := ""
	if len(headers) == 1 {
		key = headers[0]
	} else if len(keys) == 1 {
		key = keys[0]
	}
	if key == "" {
		writeGeminiError(w, http.StatusUnauthorized, "missing api key")
		return "", false
	}
	if !isAllowedKey(allowed, key) {
		writeGeminiError(w, http.StatusUnauthorized, "invalid api key")
		return "", false
	}
	parts := strings.Split(r.URL.RawQuery, "&")
	kept := make([]string, 0, len(parts))
	for _, part := range parts {
		name, _, _ := strings.Cut(part, "=")
		decoded, _ := url.QueryUnescape(name)
		if decoded != "key" {
			kept = append(kept, part)
		}
	}
	return strings.Join(kept, "&"), true
}

func writeGeminiError(w http.ResponseWriter, code int, message string) {
	statuses := map[int]string{400: "INVALID_ARGUMENT", 401: "UNAUTHENTICATED", 404: "NOT_FOUND", 500: "INTERNAL", 502: "UNAVAILABLE", 503: "UNAVAILABLE"}
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(map[string]any{"error": map[string]any{"code": code, "status": statuses[code], "message": message}})
}
