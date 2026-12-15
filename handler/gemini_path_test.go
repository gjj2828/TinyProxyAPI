package handler

import (
	"net/url"
	"testing"

	"github.com/gjj2828/TinyProxyAPI/config"
)

func TestGeminiPath(t *testing.T) {
	for _, raw := range []string{"/v1beta/models/%66ast:future2", "/v1/models/fast:generateContent", "/v1beta/models/fast:streamGenerateContent", "/v1/models/fast:countTokens", "/v1/models/fast:embedContent"} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		ep, ok := parseGeminiEndpoint(u)
		if !ok || ep.model != "fast" || ep.version == "" || ep.action == "" {
			t.Errorf("%s: %#v %v", raw, ep, ok)
		}
		if raw == "/v1beta/models/%66ast:future2" && ep != (geminiEndpoint{"v1beta", "fast", "future2"}) {
			t.Errorf("unexpected endpoint: %#v", ep)
		}
	}
}
func TestGeminiPathReject(t *testing.T) {
	for _, raw := range []string{"/v1/models/:foo", "/v1/models/.:foo", "/v1/models/..:foo", "/v1/models/a%2Fb:foo", "/v1/models/a%252Fb:foo", "/v1/models/a%5Cb:foo", "/v1/models/a%3Ab:foo", "/v1/models/%00:foo", "/v1/models/%20:foo", "/v1/models/%23:foo", "/v1/models/%3F:foo", "/v2/models/a:foo", "/v1/models/a:foo/x", "/v1/models/a", "/v1/models/a%3Afoo", "/v1/models/a:foo:bar", "/v1/models/a:2foo", "/v1/models/a:a-b"} {
		u, err := url.Parse(raw)
		if err != nil {
			t.Fatal(err)
		}
		if _, ok := parseGeminiEndpoint(u); ok {
			t.Errorf("accepted %s", raw)
		}
	}
}
func TestGeminiTarget(t *testing.T) {
	p := config.Platform{BaseURL: "https://relay.example/prefix?tenant=1", ModelAliases: map[string]string{"fast": "real"}}
	base, path, ok := geminiTarget(p, geminiEndpoint{"v1beta", "fast", "future2"})
	if !ok || base.RequestURI() != "/prefix?tenant=1" || path != "/v1beta/models/real:future2" {
		t.Fatalf("%v %q %v", base, path, ok)
	}
}
func TestGeminiTargetReject(t *testing.T) {
	for _, tc := range []struct{ base, alias string }{{"https://example.com", "../bad"}, {"https://example.com", "a:b"}, {"/relative", "real"}, {"https:///path", "real"}, {"ftp://example.com", "real"}, {"https://example.com?%6bey=x", "real"}, {"https://example.com?a=%zz", "real"}, {"https://example.com/#fragment", "real"}} {
		if _, _, ok := geminiTarget(config.Platform{BaseURL: tc.base, ModelAliases: map[string]string{"fast": tc.alias}}, geminiEndpoint{"v1", "fast", "foo"}); ok {
			t.Errorf("accepted %#v", tc)
		}
	}
}
