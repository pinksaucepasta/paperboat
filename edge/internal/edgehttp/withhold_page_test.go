package edgehttp

import (
	"bytes"
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/edge/internal/route"
)

func TestOnlyMarkupCountsAsAPage(t *testing.T) {
	for _, c := range []struct {
		name, method, kind, encoding, body string
		status                             int
		want                               bool
	}{
		{"document", "GET", "text/html; charset=utf-8", "", "\xef\xbb\xbf \n<!doctype html><p>hi", 200, true},
		{"no content type", "GET", "", "", "<html>", 200, true},
		{"xhtml", "GET", "application/xhtml+xml", "", "<?xml version='1.0'?><html/>", 200, true},
		{"compressed", "GET", "text/html", "gzip", "\x1f\x8b", 200, true},
		{"part of a page", "GET", "text/html", "", "tail</html>", 206, true},
		{"several parts", "GET", "multipart/byteranges; boundary=x", "", "--x", 206, true},
		{"unknown method", "FETCH", "text/html", "", "<html>", 200, true},
		{"webhook verification", "GET", "text/html; charset=utf-8", "", "1158201444", 200, false},
		{"empty", "GET", "text/html", "", "", 200, false},
		{"json", "GET", "application/json", "", `{"a":"<b>"}`, 200, false},
		{"script", "GET", "text/javascript", "", "<!-- x", 200, false},
		{"webhook answer", "POST", "text/html", "", "<p>ok", 200, false},
		{"page read with another method", "OPTIONS", "text/html", "", "<html>", 200, true},
		{"compressed, no content type", "GET", "", "gzip", "\x1f\x8b", 200, true},
		{"part of something untyped", "GET", "", "", "tail</html>", 206, true},
		{"UTF-16", "GET", "text/html", "", "\xff\xfe<\x00h\x00", 200, true},
		{"single-page app served as its 404", "GET", "text/html", "", "<!doctype html>", 404, true},
		{"API error", "GET", "application/json", "", `{"error":"none"}`, 404, false},
		{"redirect", "GET", "text/html", "", `<a href="/x">Found</a>`, 302, false},
		{"the app's own sign-in challenge", "GET", "text/html", "", "<h1>401", 401, false},
	} {
		request := httptest.NewRequest(c.method, "https://app.example.test/", nil)
		response := &http.Response{StatusCode: c.status, Header: http.Header{}, Body: io.NopCloser(strings.NewReader(c.body))}
		if c.kind != "" {
			response.Header.Set("Content-Type", c.kind)
		}
		if c.encoding != "" {
			response.Header.Set("Content-Encoding", c.encoding)
		}
		if got := isPage(request, response); got != c.want {
			t.Errorf("%s: isPage = %v, want %v", c.name, got, c.want)
		}
		if body, err := io.ReadAll(response.Body); err != nil || !bytes.Equal(body, []byte(c.body)) {
			t.Errorf("%s: the body changed: %q, %v", c.name, body, err)
		}
	}
}

// User decision 2026-12-22: on a public link the list of people decides who may open it in a browser, on every plan;
// APIs and webhooks stay public. Asking for the page as an API client does not get it either (401, as before).
func TestPublicLinkListGatesPagesAndLeavesAPIsPublic(t *testing.T) {
	match, decision := browserTestMatch()
	host := match.Host
	rule := match.Rule
	rule.AccessMode = "public"
	rule.MatchType, rule.Hostname, rule.PathPrefix, rule.Target = route.MatchExact, host, "/", rule.ID
	rule.Protocol, rule.OriginScheme, rule.HostID, rule.ObservedState = "http", "http", decision.Binding.HostID, "ready"
	rule.ConfigContentHash = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	rule.EdgeFailureDomain, rule.AssignmentID, rule.AssignmentGeneration = "region_01", "assignment_01", 1
	routes := route.NewRegistry("preview.example.test", "runtime.example.test")
	if err := routes.ApplyGeneration(context.Background(), 1, []route.RouteRule{rule}, func(context.Context, []route.RouteRule) error { return nil }, 0); err != nil {
		t.Fatal(err)
	}
	authority := &browserAuthorityTest{decision: decision}
	listed, calls := true, 0
	app := durablePolicyRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls++
		header, body := http.Header{"Content-Type": {"text/html"}}, "<html>secret page</html>"
		if request.URL.Path == "/api" {
			header, body = http.Header{"Content-Type": {"application/json"}}, `{"ok":true}`
		}
		if request.Header.Get("Cookie") != "" || request.Header.Get("Paperboat-Access-Token") != "" {
			t.Errorf("the app got the visitor's Paperboat credential")
		}
		if request.URL.Path == "/late" {
			listed = true // the owner saves the list while the app is answering
		}
		status := http.StatusOK
		if request.URL.Path == "/missing" {
			status = http.StatusNotFound
		}
		return &http.Response{StatusCode: status, Header: header, Body: io.NopCloser(strings.NewReader(body)), Request: request}, nil
	})
	policy, err := NewGatewayWithTransports(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 8192, MaxBodyBytes: 4096, Routes: routes,
		BrowserAccess: &BrowserAccess{Authority: authority},
		RouteListed:   func(h, id string) bool { return listed && h == host && (id == "" || id == ruleRouteID(rule)) }},
		"127.0.0.1:1", durablePolicyRoundTripFunc(func(*http.Request) (*http.Response, error) { return nil, io.EOF }), app)
	if err != nil {
		t.Fatal(err)
	}
	navigate := map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document", "Sec-Fetch-Site": "none"}
	fetch := map[string]string{"Sec-Fetch-Mode": "cors", "Sec-Fetch-Dest": "empty", "Sec-Fetch-Site": "same-origin"}
	for _, c := range []struct {
		name, method, path string
		headers            map[string]string
		cookie             bool
		status, calls      int
	}{
		{"page load, signed out", "GET", "/", navigate, false, http.StatusSeeOther, 0},
		{"page load, signed in", "GET", "/", navigate, true, http.StatusOK, 1},
		{"page asked for by curl", "GET", "/", nil, false, http.StatusUnauthorized, 1},
		{"page asked for as an API client", "GET", "/", map[string]string{"Accept": "application/json"}, false, http.StatusUnauthorized, 1},
		{"page asked for by curl with Accept html", "GET", "/", map[string]string{"Accept": "text/html"}, false, http.StatusUnauthorized, 0},
		{"page part fetched by a signed-in page", "GET", "/", fetch, true, http.StatusOK, 1},
		{"page asked for as a WebSocket", "GET", "/", map[string]string{"Connection": "Upgrade", "Upgrade": "websocket"}, false, http.StatusUnauthorized, 1},
		{"page asked for with DELETE", "DELETE", "/", nil, false, http.StatusUnauthorized, 1},
		{"page behind a 404", "GET", "/missing", nil, false, http.StatusNotFound, 1},
		{"API", "GET", "/api", nil, false, http.StatusOK, 1},
		{"webhook", "POST", "/", map[string]string{"Content-Type": "application/json"}, false, http.StatusOK, 1},
	} {
		request := httptest.NewRequest(c.method, "https://"+host+c.path, strings.NewReader(""))
		request.Host, request.RemoteAddr = host, "198.51.100.7:4000"
		for k, v := range c.headers {
			request.Header.Set(k, v)
		}
		if c.cookie {
			request.AddCookie(&http.Cookie{Name: browserEdgeCookie, Value: "session"})
		}
		got := httptest.NewRecorder()
		calls = 0
		policy.ServeHTTP(got, request)
		if got.Code != c.status || calls != c.calls || got.Code != http.StatusOK && strings.Contains(got.Body.String(), "secret page") {
			t.Errorf("%s: status %d (want %d), app asked %d times (want %d): %q", c.name, got.Code, c.status, calls, c.calls, got.Body.String())
		}
	}
	// a made-up or refused session is no sign-in
	authority.revoked.Store(true)
	request := httptest.NewRequest("GET", "https://"+host+"/", nil)
	request.Host, request.RemoteAddr = host, "198.51.100.7:4000"
	request.AddCookie(&http.Cookie{Name: browserEdgeCookie, Value: "made-up"})
	got := httptest.NewRecorder()
	policy.ServeHTTP(got, request)
	if got.Code != http.StatusUnauthorized || strings.Contains(got.Body.String(), "secret page") {
		t.Fatalf("a refused session read the page: %d %q", got.Code, got.Body.String())
	}
	// a public link without a list is unchanged
	listed = false
	request = httptest.NewRequest("GET", "https://"+host+"/", nil)
	request.Host, request.RemoteAddr = host, "198.51.100.7:4000"
	got = httptest.NewRecorder()
	policy.ServeHTTP(got, request)
	if got.Code != http.StatusOK {
		t.Fatalf("without a list: %d", got.Code)
	}
	// a list saved while the request was on its way already holds for its answer
	request = httptest.NewRequest("GET", "https://"+host+"/late", nil)
	request.Host, request.RemoteAddr = host, "198.51.100.7:4000"
	got = httptest.NewRecorder()
	policy.ServeHTTP(got, request)
	if got.Code != http.StatusUnauthorized || strings.Contains(got.Body.String(), "secret page") {
		t.Fatalf("a list saved meanwhile: %d %q", got.Code, got.Body.String())
	}
}
