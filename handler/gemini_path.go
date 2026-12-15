package handler

import (
	"net/url"
	"strings"
	"unicode"

	"github.com/gjj2828/TinyProxyAPI/config"
)

type geminiEndpoint struct{ version, model, action string }

func validGeminiModel(model string) bool {
	if model == "" || model == "." || model == ".." {
		return false
	}
	for _, r := range model {
		if unicode.IsControl(r) || unicode.IsSpace(r) || strings.ContainsRune(`/\:%?#`, r) {
			return false
		}
	}
	return true
}

func validGeminiAction(action string) bool {
	for i, r := range action {
		letter := r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z'
		if !letter && (i == 0 || r < '0' || r > '9') {
			return false
		}
	}
	return action != ""
}

func parseGeminiEndpoint(u *url.URL) (geminiEndpoint, bool) {
	if u == nil {
		return geminiEndpoint{}, false
	}
	parts := strings.Split(u.EscapedPath(), "/")
	if len(parts) != 4 || parts[0] != "" || (parts[1] != "v1" && parts[1] != "v1beta") || parts[2] != "models" {
		return geminiEndpoint{}, false
	}
	pair := strings.Split(parts[3], ":")
	if len(pair) != 2 || !validGeminiAction(pair[1]) {
		return geminiEndpoint{}, false
	}
	model, err := url.PathUnescape(pair[0])
	if err != nil || !validGeminiModel(model) {
		return geminiEndpoint{}, false
	}
	return geminiEndpoint{parts[1], model, pair[1]}, true
}

func geminiTarget(p config.Platform, ep geminiEndpoint) (*url.URL, string, bool) {
	model := ep.model
	if alias, found := p.ModelAliases[model]; found {
		model = alias
	}
	if !validGeminiModel(model) || (ep.version != "v1" && ep.version != "v1beta") || !validGeminiAction(ep.action) {
		return nil, "", false
	}
	base, err := url.Parse(p.BaseURL)
	if err != nil || (base.Scheme != "http" && base.Scheme != "https") || base.Host == "" || base.Hostname() == "" || base.Fragment != "" || strings.Contains(p.BaseURL, "#") {
		return nil, "", false
	}
	query, err := url.ParseQuery(base.RawQuery)
	if err != nil {
		return nil, "", false
	}
	if _, exists := query["key"]; exists {
		return nil, "", false
	}
	return base, "/" + ep.version + "/models/" + model + ":" + ep.action, true
}
