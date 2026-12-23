package edgehttp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

// A browser page load is a document or frame navigation, or an old client that sends no Sec-Fetch headers but asks for
// HTML. fetch/XHR, WebSocket upgrades, subresources and webhooks are not.
func TestPageLoadDetection(t *testing.T) {
	for _, c := range []struct {
		name    string
		method  string
		headers map[string]string
		want    bool
	}{
		{"document navigation", "GET", map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}, true},
		{"iframe navigation", "GET", map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "iframe"}, true},
		{"form post navigation", "POST", map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}, true},
		{"no Sec-Fetch, Accept html", "GET", map[string]string{"Accept": "text/html,application/xhtml+xml"}, true},
		{"no Sec-Fetch, Accept HTML mixed case", "GET", map[string]string{"Accept": "Text/HTML"}, true},
		{"fetch", "GET", map[string]string{"Sec-Fetch-Mode": "cors", "Sec-Fetch-Dest": "empty", "Accept": "text/html"}, false},
		{"xhr same-origin", "POST", map[string]string{"Sec-Fetch-Mode": "same-origin", "Sec-Fetch-Dest": "empty"}, false},
		{"script subresource", "GET", map[string]string{"Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Dest": "script"}, false},
		{"image subresource", "GET", map[string]string{"Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Dest": "image", "Accept": "image/*,text/html"}, false},
		{"object embed", "GET", map[string]string{"Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Dest": "object"}, true},
		{"embed", "GET", map[string]string{"Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Dest": "embed"}, true},
		{"websocket upgrade", "GET", map[string]string{"Connection": "Upgrade", "Upgrade": "websocket", "Sec-Fetch-Mode": "websocket", "Sec-Fetch-Dest": "websocket"}, false},
		{"websocket upgrade, no Sec-Fetch, Accept html", "GET", map[string]string{"Connection": "Upgrade", "Upgrade": "websocket", "Accept": "text/html"}, false},
		{"webhook post", "POST", map[string]string{"Content-Type": "application/json", "Accept": "*/*"}, false},
		{"api client", "GET", map[string]string{"Accept": "application/json"}, false},
		{"curl default", "GET", map[string]string{"Accept": "*/*"}, false},
		{"no headers at all", "GET", nil, false},
	} {
		r := httptest.NewRequest(c.method, "https://app.example.test/", nil)
		for k, v := range c.headers {
			r.Header.Set(k, v)
		}
		if got := pageLoad(r); got != c.want {
			t.Errorf("%s: pageLoad = %v, want %v", c.name, got, c.want)
		}
	}
}

// A public tunnel route the server marked navigation-gated (Free plan): a page load without a session starts sign-in
// (or, when it cannot, answers the plan's sign-in page), anything else is told to bring an access key, and neither reaches
// the carrier; a signed-in page load does. A host the server did not mark (Pro/Team) is fully public.
func TestFreeNavigationGateOnAPublicTunnelRoute(t *testing.T) {
	match, decision := browserTestMatch()
	host := match.Host
	rule := match.Rule
	rule.AccessMode = "public"
	rule.MatchType, rule.Hostname, rule.PathPrefix, rule.Target = route.MatchExact, host, "/", rule.ID
	rule.Protocol, rule.OriginScheme, rule.HostID, rule.ObservedState = "http", "http", decision.Binding.HostID, "ready"
	rule.ConfigContentHash = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	rule.EdgeFailureDomain, rule.AssignmentID, rule.AssignmentGeneration = "region_01", "assignment_01", 1
	paid := rule
	paid.ID, paid.RouteID, paid.Hostname, paid.Target = "route_paid", "route_paid", "paid.customer.test", "route_paid"
	routes := route.NewRegistry("preview.example.test", "runtime.example.test")
	if err := routes.ApplyGeneration(context.Background(), 1, []route.RouteRule{rule, paid}, func(context.Context, []route.RouteRule) error { return nil }, 0); err != nil {
		t.Fatal(err)
	}
	authority := &browserAuthorityTest{decision: decision}
	var calls int
	var lastBrowser bool
	var lastAssertion string
	canonical := durablePolicyRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls++
		_, lastBrowser = request.Context().Value(browserDecisionKey{}).(connectorprotocol.IngressDecision)
		lastAssertion = request.Header.Get("Paperboat-Visitor-Assertion")
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok")), Request: request}, nil
	})
	policy, err := NewGatewayWithTransports(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 8192, MaxBodyBytes: 4096, Routes: routes,
		BrowserAccess:   &BrowserAccess{Authority: authority},
		NavigationGated: func(h string) bool { return h == host }},
		"127.0.0.1:1", durablePolicyRoundTripFunc(func(*http.Request) (*http.Response, error) { return nil, io.EOF }), canonical)
	if err != nil {
		t.Fatal(err)
	}
	serve := func(target, method string, headers map[string]string, cookie bool) *httptest.ResponseRecorder {
		request := httptest.NewRequest(method, "https://"+target+"/page", strings.NewReader(""))
		request.Host, request.RemoteAddr = target, "198.51.100.7:4000"
		for k, v := range headers {
			request.Header.Set(k, v)
		}
		if cookie {
			request.AddCookie(&http.Cookie{Name: browserEdgeCookie, Value: "session"})
		}
		recorder := httptest.NewRecorder()
		policy.ServeHTTP(recorder, request)
		return recorder
	}
	navigate := map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document", "Sec-Fetch-Site": "none"}
	// page loads without a session never reach the app
	if got := serve(host, "GET", navigate, false); got.Code != http.StatusSeeOther || !strings.HasPrefix(got.Header().Get("Location"), testLoginOrigin) || calls != 0 {
		t.Fatalf("document navigation: %d %q calls %d", got.Code, got.Header().Get("Location"), calls)
	}
	for name, headers := range map[string]map[string]string{
		"no Sec-Fetch, Accept html": {"Accept": "text/html"},
		"iframe":                    {"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "iframe"},
	} {
		if got := serve(host, "GET", headers, false); got.Code != http.StatusUnauthorized || !strings.Contains(got.Body.String(), "free plan") || calls != 0 {
			t.Fatalf("%s: %d calls %d body %q", name, got.Code, calls, got.Body.String())
		}
	}
	// everything that is not a page load needs an access key
	for name, c := range map[string]struct {
		method  string
		headers map[string]string
	}{
		"fetch":        {"GET", map[string]string{"Sec-Fetch-Mode": "cors", "Sec-Fetch-Dest": "empty"}},
		"subresource":  {"GET", map[string]string{"Sec-Fetch-Mode": "no-cors", "Sec-Fetch-Dest": "script"}},
		"webhook post": {"POST", map[string]string{"Content-Type": "application/json"}},
		"api client":   {"GET", map[string]string{"Accept": "application/json"}},
		"websocket":    {"GET", map[string]string{"Connection": "Upgrade", "Upgrade": "websocket"}},
	} {
		before := calls
		if got := serve(host, c.method, c.headers, false); got.Code != http.StatusUnauthorized || !strings.Contains(got.Body.String(), "needs an access key") || calls != before {
			t.Fatalf("%s: %d calls %d", name, got.Code, calls-before)
		}
	}
	// a signed-in page load reaches the app
	before := calls
	if got := serve(host, "GET", navigate, true); got.Code != http.StatusOK || calls != before+1 {
		t.Fatalf("signed-in navigation: %d calls %d body %q", got.Code, calls-before, got.Body.String())
	}
	// the gate only signs in: the page load forwards on the public decision, never as a browser stream that a pb
	// older than f27966f5d refuses on a public lease (the edge answered 502 "unexpected EOF"); the app still learns
	// who signed in
	if lastBrowser || !strings.HasPrefix(lastAssertion, "visitor-jwt-") {
		t.Fatalf("signed-in navigation forwarded with browser decision %v, assertion %q", lastBrowser, lastAssertion)
	}
	// a revoked/denied session is not let through
	authority.revoked.Store(true)
	before = calls
	if got := serve(host, "GET", navigate, true); got.Code == http.StatusOK || calls != before {
		t.Fatalf("denied session: %d calls %d", got.Code, calls-before)
	}
	// a host the server did not mark (Pro, Team, operator override) stays fully public
	before = calls
	if got := serve("paid.customer.test", "GET", navigate, false); got.Code != http.StatusOK || calls != before+1 {
		t.Fatalf("unmarked host navigation: %d calls %d", got.Code, calls-before)
	}
}

// The owner's browser keeps an edge cookie whose console session was replaced by a new sign-in. Control answers 401
// (the grant ended): the page load drops the cookie and signs in again, never the "cannot open it" 404. A signed-in
// stranger gets the free-plan rule (403), not a 404.
func TestEndedSessionSignsInAgainOnAGatedRoute(t *testing.T) {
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
	var calls int
	canonical := durablePolicyRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		calls++
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{}, Body: io.NopCloser(strings.NewReader("ok")), Request: request}, nil
	})
	policy, err := NewGatewayWithTransports(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 8192, MaxBodyBytes: 4096, Routes: routes,
		BrowserAccess:   &BrowserAccess{Authority: authority},
		NavigationGated: func(h string) bool { return h == host }},
		"127.0.0.1:1", durablePolicyRoundTripFunc(func(*http.Request) (*http.Response, error) { return nil, io.EOF }), canonical)
	if err != nil {
		t.Fatal(err)
	}
	navigate := func() *httptest.ResponseRecorder {
		request := httptest.NewRequest("GET", "https://"+host+"/page", nil)
		request.Host, request.RemoteAddr = host, "198.51.100.7:4000"
		request.Header.Set("Sec-Fetch-Mode", "navigate")
		request.Header.Set("Sec-Fetch-Dest", "document")
		request.Header.Set("Sec-Fetch-Site", "none")
		request.AddCookie(&http.Cookie{Name: browserEdgeCookie, Value: "session"})
		recorder := httptest.NewRecorder()
		policy.ServeHTTP(recorder, request)
		return recorder
	}
	// The owner on a new device (no session yet) is offered the sign-in, never "not found".
	fresh := httptest.NewRequest("GET", "https://"+host+"/page", nil)
	fresh.Host, fresh.RemoteAddr = host, "198.51.100.8:4000"
	fresh.Header.Set("Sec-Fetch-Mode", "navigate")
	fresh.Header.Set("Sec-Fetch-Dest", "document")
	fresh.Header.Set("Sec-Fetch-Site", "none")
	newDevice := httptest.NewRecorder()
	policy.ServeHTTP(newDevice, fresh)
	if newDevice.Code != http.StatusSeeOther || !strings.HasPrefix(newDevice.Header().Get("Location"), testLoginOrigin) {
		t.Fatalf("new device: %d %q body %q", newDevice.Code, newDevice.Header().Get("Location"), newDevice.Body.String())
	}
	authority.failure = control.ErrBrowserUnauthenticated
	got := navigate()
	if got.Code != http.StatusSeeOther || !strings.HasPrefix(got.Header().Get("Location"), testLoginOrigin) || calls != 0 {
		t.Fatalf("ended session: %d %q calls %d body %q", got.Code, got.Header().Get("Location"), calls, got.Body.String())
	}
	cleared := false
	for _, c := range got.Result().Cookies() {
		if c.Name == browserEdgeCookie && c.MaxAge < 0 {
			cleared = true
		}
	}
	if !cleared {
		t.Fatalf("ended session cookie was not dropped: %v", got.Header().Values("Set-Cookie"))
	}
	// A signed-in stranger (control's 403) is told the free-plan rule, not "Page not found".
	authority.failure = &control.RequestFailure{Status: http.StatusForbidden, Err: control.ErrBrowserDenied}
	if got := navigate(); got.Code != http.StatusForbidden || !strings.Contains(got.Body.String(), "free plan") || !strings.Contains(got.Body.String(), "Use a different account") || calls != 0 {
		t.Fatalf("stranger: %d calls %d body %q", got.Code, calls, got.Body.String())
	}
	// User decision 2026-12-02: a removed viewer or another account (control's 404 or 403) gets the no-access page with
	// a sign-in, never "not found"; only no live machine (control's 409 route_unavailable) is a retryable 503.
	authority.failure = &control.RequestFailure{Status: http.StatusNotFound, Err: control.ErrBrowserDenied}
	if got := navigate(); got.Code != http.StatusForbidden || !strings.Contains(got.Body.String(), "Use a different account") || calls != 0 {
		t.Fatalf("removed viewer: %d body %q", got.Code, got.Body.String())
	}
	authority.failure = &control.RequestFailure{Status: http.StatusServiceUnavailable, Err: control.ErrControlUnavailable}
	if got := navigate(); got.Code != http.StatusServiceUnavailable || strings.Contains(got.Body.String(), "free plan") || calls != 0 {
		t.Fatalf("control unavailable: %d body %q", got.Code, got.Body.String())
	}
	// #151: no live machine behind the route (control's 409 route_unavailable) is the retryable offline page, never
	// "could not check your access" and never the free-plan rule.
	authority.failure = &control.RequestFailure{Status: http.StatusConflict, Err: control.ErrBrowserRouteUnavailable}
	if got := navigate(); got.Code != http.StatusServiceUnavailable || got.Header().Get("X-Paperboat-Error") != "route_unavailable" || got.Header().Get("Retry-After") != "1" ||
		!strings.Contains(got.Body.String(), "offline or reconnecting") || strings.Contains(got.Body.String(), "free plan") || calls != 0 {
		t.Fatalf("no live machine: %d %v body %q", got.Code, got.Header(), got.Body.String())
	}
	authority.failure = nil
	if got := navigate(); got.Code != http.StatusOK || calls != 1 {
		t.Fatalf("owner after signing in again: %d calls %d body %q", got.Code, calls, got.Body.String())
	}
}
