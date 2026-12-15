package handler

import (
	"encoding/json"
	"net/http"
	"sort"
	"strconv"

	"github.com/gjj2828/TinyProxyAPI/matcher"
)

func handleGeminiModels(w http.ResponseWriter, r *http.Request, m *matcher.Matcher) {
	if _, ok := authorizeGemini(w, r, m.GetAllowedKeys()); !ok {
		return
	}
	q := r.URL.Query()
	size := 50
	if s := q.Get("pageSize"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 {
			writeGeminiError(w, 400, "invalid page size")
			return
		}
		if n > 0 {
			size = n
		}
		if size > 1000 {
			size = 1000
		}
	}
	names := make([]string, 0)
	for name := range m.GetModels() {
		names = append(names, name)
	}
	sort.Strings(names)
	start := 0
	if s := q.Get("pageToken"); s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 0 || n >= len(names) {
			writeGeminiError(w, 400, "invalid page token")
			return
		}
		start = n
	}
	end := start + size
	if end > len(names) {
		end = len(names)
	}
	type model struct {
		Name        string `json:"name"`
		DisplayName string `json:"displayName"`
	}
	result := struct {
		Models []model `json:"models"`
		Next   string  `json:"nextPageToken,omitempty"`
	}{Models: make([]model, 0, end-start)}
	for _, name := range names[start:end] {
		result.Models = append(result.Models, model{Name: "models/" + name, DisplayName: name})
	}
	if end < len(names) {
		result.Next = strconv.Itoa(end)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(result)
}
