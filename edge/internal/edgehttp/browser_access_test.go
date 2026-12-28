package edgehttp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

// testLoginOrigin is the one console origin the fake server names; like the real server it refuses a handoff from any other.
const testLoginOrigin = "https://login.example.test"

type browserAuthorityTest struct {
	revoked  atomic.Bool
	calls    atomic.Int32
	decision connectorprotocol.IngressDecision
	failure  error
	moved    atomic.Pointer[connectorprotocol.IngressDecision] // when set, the decision control answers now
	lookup   error                                             // control's answer to Lookup; nil is "no such name"
}

func (a *browserAuthorityTest) Lookup(context.Context, string, string, string) error {
	a.calls.Add(1)
	if a.lookup == nil {
		return &control.RequestFailure{Status: http.StatusNotFound, Err: control.ErrBrowserDenied}
	}
	return a.lookup
}

func (a *browserAuthorityTest) Begin(context.Context, string, string) (control.BrowserBegin, error) {
	a.calls.Add(1)
	return control.BrowserBegin{TransactionID: "bat_test", State: "nonce", ExpiresAt: time.Now().Add(time.Minute), LoginOrigin: testLoginOrigin}, nil
}
func (a *browserAuthorityTest) Redeem(_ context.Context, tx, state, handoff, host, origin string) (control.BrowserSession, error) {
	a.calls.Add(1)
	if origin != testLoginOrigin {
		return control.BrowserSession{}, control.ErrControlUnavailable
	}
	if handoff == "bah_denied" { // control's answer for an account the resource does not admit
		return control.BrowserSession{}, &control.RequestFailure{Status: http.StatusForbidden, Err: control.ErrBrowserNoAccess}
	}
	if handoff == "bah_nothing" { // control's answer for a denied sign-in at a name no resource owns
		return control.BrowserSession{}, &control.RequestFailure{Status: http.StatusNotFound, Err: control.ErrBrowserDenied}
	}
	if handoff == "bah_busy" { // control's 429 browser_access_busy
		return control.BrowserSession{}, &control.RequestFailure{Status: http.StatusTooManyRequests, Err: control.ErrBrowserCapacity}
	}
	if handoff == "bah_down" { // control's 503 authorization_unavailable
		return control.BrowserSession{}, &control.RequestFailure{Status: http.StatusServiceUnavailable, Err: control.ErrControlUnavailable}
	}
	if tx != "bat_test" || state != "nonce" || handoff != "bah_test" || host != "app.example.test" {
		return control.BrowserSession{}, control.ErrBrowserDenied
	}
	return control.BrowserSession{Token: "session", ReturnPath: "/app?q=1", ExpiresAt: time.Now().Add(time.Hour)}, nil
}
func (a *browserAuthorityTest) Authorize(context.Context, control.BrowserAuthorizeRequest) (connectorprotocol.IngressDecision, error) {
	a.calls.Add(1)
	if a.revoked.Load() {
		return connectorprotocol.IngressDecision{}, control.ErrBrowserDenied
	}
	next := a.decision
	if moved := a.moved.Load(); moved != nil {
		next = *moved
	}
	next.IssuedAt = time.Now().UTC()
	next.ExpiresAt = next.IssuedAt.Add(150 * time.Millisecond)
	next.VisitorAssertion = "visitor-jwt-" + next.IssuedAt.Format(time.RFC3339Nano) // fresh per answer, never a revocation
	return next, a.failure
}

func TestBrowserCallbackRejectsForgedReturnBeforeRedemption(t *testing.T) {
	for _, tc := range []struct {
		name, origin, cookie, body string
		status, calls              int
	}{
		{"valid", "https://login.example.test", "__Host-pb-handoff=bat_test.nonce", "transaction_id=bat_test&handoff=bah_test", 303, 1},
		{"sibling", "https://evil.example.test", "__Host-pb-handoff=bat_test.nonce", "transaction_id=bat_test&handoff=bah_test", 503, 1},
		{"null origin", "null", "__Host-pb-handoff=bat_test.nonce", "transaction_id=bat_test&handoff=bah_test", 403, 0},
		{"duplicate cookie", "https://login.example.test", "__Host-pb-handoff=bat_test.nonce; __Host-pb-handoff=bat_test.evil", "transaction_id=bat_test&handoff=bah_test", 403, 0},
		{"wrong transaction", "https://login.example.test", "__Host-pb-handoff=bat_other.nonce", "transaction_id=bat_test&handoff=bah_test", 403, 0},
		{"duplicate field", "https://login.example.test", "__Host-pb-handoff=bat_test.nonce", "transaction_id=bat_test&handoff=bah_test&handoff=evil", 400, 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			a := &browserAuthorityTest{}
			b := BrowserAccess{Authority: a}
			r := httptest.NewRequest("POST", "https://app.example.test"+browserCallbackPath, strings.NewReader(tc.body))
			r.Header.Set("Origin", tc.origin)
			r.Header.Set("Cookie", tc.cookie)
			r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
			w := httptest.NewRecorder()
			b.callback(w, r, true)
			if w.Code != tc.status || int(a.calls.Load()) != tc.calls {
				t.Fatalf("status=%d calls=%d", w.Code, a.calls.Load())
			}
			if w.Header().Get("Cache-Control") != "no-store" {
				t.Fatal("callback cacheable")
			}
			if tc.status == 303 {
				if w.Header().Get("Location") != "/app?q=1" {
					t.Fatal("return path changed")
				}
				for _, c := range w.Result().Cookies() {
					if c.Name == browserEdgeCookie && (!c.Secure || !c.HttpOnly || c.Domain != "" || c.Path != "/" || c.SameSite != http.SameSiteLaxMode) {
						t.Fatal("unsafe edge cookie")
					}
				}
			}
		})
	}
}

func TestBrowserNavigationAndWebhookSemantics(t *testing.T) {
	for _, method := range []string{"POST", "PUT", "DELETE", "OPTIONS", "GET"} {
		a := &browserAuthorityTest{}
		b := BrowserAccess{Authority: a}
		r := httptest.NewRequest(method, "https://app.example.test/hook", nil)
		w := httptest.NewRecorder()
		b.begin(w, r, "app.example.test")
		if w.Code != 401 || a.calls.Load() != 0 || w.Header().Get("Location") != "" {
			t.Fatalf("%s redirected non-navigation", method)
		}
	}
	a := &browserAuthorityTest{}
	b := BrowserAccess{Authority: a}
	r := httptest.NewRequest("GET", "https://app.example.test/app?q=1", nil)
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Sec-Fetch-Dest", "document")
	w := httptest.NewRecorder()
	b.begin(w, r, "app.example.test")
	u, e := url.Parse(w.Header().Get("Location"))
	if e != nil || w.Code != 303 || u.Host != "login.example.test" || u.Query().Get("transaction_id") != "bat_test" || len(u.Query()) != 1 {
		t.Fatal("untrusted login redirect")
	}
	if strings.Contains(w.Header().Get("Location"), "nonce") {
		t.Fatal("state in URL")
	}
}
func TestBrowserReturnAndApplicationCredentialIsolation(t *testing.T) {
	for _, p := range []string{"//evil.test/x", "/%2fexample.test", "/%5cevil.test", "/a\r\nb", "https://evil.test", "/" + strings.Repeat("x", 2048)} {
		if safeBrowserReturn(p) {
			t.Fatalf("unsafe return accepted: %q", p)
		}
	}
	h := http.Header{"Cookie": []string{"app_session=keep; __Host-pb-edge=secret; __Host-pb-session=secret; pb-dev-session=secret"}, "Authorization": []string{"Bearer application"}, "Paperboat-Token": []string{"secret"}}
	stripBrowserRequestCredentials(h)
	if h.Get("Cookie") != "app_session=keep" || h.Get("Authorization") != "Bearer application" || h.Get("Paperboat-Token") != "" {
		t.Fatal("application/auth credential separation failed")
	}
	h = http.Header{"Set-Cookie": []string{"__Host-pb-edge=forged; Secure; Path=/", "app=keep; Path=/"}}
	stripBrowserResponseCredentials(h)
	if len(h.Values("Set-Cookie")) != 1 || h.Get("Set-Cookie") != "app=keep; Path=/" {
		t.Fatal("origin set access cookie")
	}
}
func browserTestMatch() (route.RouteMatch, connectorprotocol.IngressDecision) {
	d := publicTCPDecision(time.Now().UTC(), 4001)
	d.Binding.Protocol = "http"
	d.Binding.OriginScheme = "http"
	d.Binding.PathPrefix = "/"
	d.Binding.ListenerID = ""
	d.Binding.PublicPort = 0
	d.Binding.Audience = "private"
	d.PrincipalID = "viewer"
	d.GrantID = "grant"
	d.GrantGeneration = 1
	d.IssuedAt = time.Now().UTC()
	d.ExpiresAt = d.IssuedAt.Add(150 * time.Millisecond)
	b := d.Binding
	m := route.RouteMatch{Host: b.Hostname, Rule: route.RouteRule{ID: b.RouteID, RouteID: b.RouteID, Revision: b.RouteGeneration, RouteGeneration: b.RouteGeneration, AccountID: b.AccountID, TunnelID: b.TunnelID, AccessMode: b.Audience, Node: d.EdgeNodeID, EdgeProcessEpoch: d.EdgeProcessEpoch, ConnectorID: d.ConnectorID, ConnectorSessionID: d.SessionID, ConnectorProcessGeneration: d.ProcessGeneration, ConfigGeneration: d.ConfigGeneration, Kind: route.TunnelHTTPSWSS}}
	return m, d
}

func TestBrowserDecisionRequiresExactViewerPolicyGeneration(t *testing.T) {
	match, decision := browserTestMatch()
	match.Rule.ViewerPolicyGeneration = decision.PolicyGeneration
	if !browserDecisionMatches(decision, match) {
		t.Fatal("matching viewer policy generation was rejected")
	}
	decision.PolicyGeneration++
	if browserDecisionMatches(decision, match) {
		t.Fatal("stale viewer policy generation was accepted")
	}
}

func TestBrowserDecisionOnANewerRouteGenerationServesTheActiveRule(t *testing.T) {
	match, decision := browserTestMatch()
	decision.Binding.RouteGeneration++
	if !browserDecisionMatches(decision, match) {
		t.Fatal("decision on the newer route generation was refused while the route update is applied")
	}
	match.Rule.RouteGeneration += 2
	if browserDecisionMatches(decision, match) {
		t.Fatal("decision older than the rule was accepted")
	}
}

func TestBrowserAuthorizationOutlivesTTLUntilRevokedAndDeniesNewAdmissions(t *testing.T) {
	m, d := browserTestMatch()
	a := &browserAuthorityTest{decision: d}
	b := BrowserAccess{Authority: a}
	r := httptest.NewRequest("GET", "https://"+m.Host+"/", nil)
	r.AddCookie(&http.Cookie{Name: browserEdgeCookie, Value: "token"})
	r.Header.Set("Sec-Fetch-Site", "same-origin")
	w := httptest.NewRecorder()
	allowed, finish, ok := b.authorize(w, r, m, "")
	if !ok {
		t.Fatalf("authorize status=%d", w.Code)
	}
	select {
	case <-allowed.Context().Done():
		t.Fatal("admitted browser request expired")
	case <-time.After(300 * time.Millisecond):
	}
	a.revoked.Store(true)
	select {
	case <-allowed.Context().Done():
	case <-time.After(3 * time.Second):
		t.Fatal("revocation retained browser request")
	}
	finish()
	a.revoked.Store(false)
	a.failure = control.ErrBrowserDenied
	w = httptest.NewRecorder()
	_, finish, ok = b.authorize(w, r, m, "")
	finish()
	if ok || w.Code != 403 {
		t.Fatalf("denial forwarded or not 403: %d", w.Code)
	}
	a.failure = errors.New("control lost")
	w = httptest.NewRecorder()
	_, finish, ok = b.authorize(w, r, m, "")
	finish()
	if ok || w.Code != 503 {
		t.Fatal("control loss forwarded")
	}
}

func TestBrowserCookieRequestsFromSiblingHostsAreRefused(t *testing.T) {
	// Without a public-suffix listing a sibling tunnel host is same-site, so
	// the edge must refuse cookie-carrying requests it started other than as a
	// top-level document navigation.
	m, d := browserTestMatch()
	for _, c := range []struct {
		name, site, mode, dest, method string
		origin, referer                string
		allowed                        bool
	}{
		{"no fetch metadata", "", "", "", "GET", "", "", false},
		{"no fetch metadata, same-origin Origin", "", "", "", "GET", "https://" + m.Host, "", true},
		{"no fetch metadata, sibling Origin", "", "", "", "GET", "https://other.example.test", "", false},
		{"no fetch metadata, null Origin", "", "", "", "GET", "null", "", false},
		{"no fetch metadata, same-origin Referer", "", "", "", "GET", "", "https://" + m.Host + "/page", true},
		{"no fetch metadata, sibling Referer", "", "", "", "GET", "", "https://other.example.test/page", false},
		{"no fetch metadata, http Referer", "", "", "", "GET", "", "http://" + m.Host + "/page", false},
		{"unknown fetch site, no Origin", "bogus", "cors", "empty", "GET", "", "", false},
		{"same origin fetch", "same-origin", "cors", "empty", "GET", "", "", true},
		{"typed address", "none", "navigate", "document", "GET", "", "", true},
		{"sibling top-level navigation", "same-site", "navigate", "document", "GET", "", "", true},
		{"cross-site top-level navigation", "cross-site", "navigate", "document", "GET", "", "", true},
		{"sibling fetch", "same-site", "cors", "empty", "GET", "", "", false},
		{"sibling image", "same-site", "no-cors", "image", "GET", "", "", false},
		{"sibling websocket", "same-site", "websocket", "websocket", "GET", "", "", false},
		{"sibling iframe", "same-site", "navigate", "iframe", "GET", "", "", false},
		{"sibling form post", "same-site", "navigate", "document", "POST", "", "", false},
		{"cross-site fetch", "cross-site", "cors", "empty", "GET", "", "", false},
	} {
		a := &browserAuthorityTest{decision: d}
		b := BrowserAccess{Authority: a}
		r := httptest.NewRequest(c.method, "https://"+m.Host+"/", nil)
		r.AddCookie(&http.Cookie{Name: browserEdgeCookie, Value: "token"})
		for k, v := range map[string]string{"Sec-Fetch-Site": c.site, "Sec-Fetch-Mode": c.mode, "Sec-Fetch-Dest": c.dest} {
			if v != "" {
				r.Header.Set(k, v)
			}
		}
		if c.method == "POST" {
			r.Header.Set("Origin", "https://"+m.Host)
		}
		if c.origin != "" {
			r.Header.Set("Origin", c.origin)
		}
		if c.referer != "" {
			r.Header.Set("Referer", c.referer)
		}
		w := httptest.NewRecorder()
		_, finish, ok := b.authorize(w, r, m, "")
		finish()
		if ok != c.allowed || (!c.allowed && (w.Code != 404 || a.calls.Load() != 0)) {
			t.Fatalf("%s: allowed=%v status=%d", c.name, ok, w.Code)
		}
	}
}

// A name that exists answers a signed-in account it does not admit "no access" with the switch-account link, live or
// offline (user decision 2026-12-15: offline answered "not found", read as broken); only a name no resource owns is
// "not found", with the same link.
func TestBrowserCallbackDeniedAnswersNoAccessWithSwitchAccountLink(t *testing.T) {
	for _, c := range []struct {
		name, handoff string
		live          bool
		status        int
		message       string
	}{
		{"live name", "bah_denied", true, 403, noAccessMessage},
		{"offline name", "bah_denied", false, 403, noAccessMessage},
		{"no such name", "bah_nothing", false, 404, notFoundMessage},
	} {
		b := BrowserAccess{Authority: &browserAuthorityTest{}}
		r := httptest.NewRequest("POST", "https://app.example.test"+browserCallbackPath, strings.NewReader("transaction_id=bat_test&handoff="+c.handoff))
		r.Header.Set("Origin", "https://login.example.test")
		r.Header.Set("Cookie", "__Host-pb-handoff=bat_test.nonce")
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		b.callback(w, r, c.live)
		body := w.Body.String()
		if w.Code != c.status || !strings.Contains(body, c.message) || !strings.Contains(body, "Use a different account") ||
			!strings.Contains(body, "https://login.example.test/.paperboat/access/login?switch=1&amp;transaction_id=bat_test") {
			t.Fatalf("%s: status=%d body=%s", c.name, w.Code, body)
		}
	}
}

// Seen 11-30 (support_1bd3db66…): a signed-in stranger on a Free plan public link got "Page not found" at the
// sign-in callback. The link is no secret (APIs reach it), so the callback says the free-plan rule, with the switch
// link; a private name keeps the 404 above.
func TestBrowserCallbackDeniedOnAFreePublicLinkSaysTheRule(t *testing.T) {
	b := BrowserAccess{Authority: &browserAuthorityTest{}, NavigationGated: func(h string) bool { return h == "app.example.test" }}
	r := httptest.NewRequest("POST", "https://app.example.test"+browserCallbackPath, strings.NewReader("transaction_id=bat_test&handoff=bah_denied"))
	r.Header.Set("Origin", "https://login.example.test")
	r.Header.Set("Cookie", "__Host-pb-handoff=bat_test.nonce")
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	b.callback(w, r, true)
	body := w.Body.String()
	if w.Code != 403 || !strings.Contains(body, "This account doesn’t have access to this link") || strings.Contains(body, notFoundMessage) || !strings.Contains(body, "switch=1&amp;transaction_id=bat_test") {
		t.Fatalf("status=%d body=%s", w.Code, body)
	} // A transaction control does not know (404) is not a refusal of this account: never the free-plan rule.
	r = httptest.NewRequest("POST", "https://app.example.test"+browserCallbackPath, strings.NewReader("transaction_id=bat_other&handoff=bah_test"))
	r.Header.Set("Origin", "https://login.example.test")
	r.Header.Set("Cookie", "__Host-pb-handoff=bat_other.nonce")
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w = httptest.NewRecorder()
	b.callback(w, r, true)
	if body = w.Body.String(); w.Code == 404 || w.Code == 503 {
		t.Fatalf("unknown transaction: status=%d body=%s", w.Code, body)
	}
}

func TestBrowserUnauthenticatedBeginStillRedirectsToSignIn(t *testing.T) {
	b := BrowserAccess{Authority: &browserAuthorityTest{}}
	r := httptest.NewRequest("GET", "https://app.example.test/x", nil)
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Sec-Fetch-Dest", "document")
	w := httptest.NewRecorder()
	b.begin(w, r, "app.example.test")
	if w.Code != 303 || w.Header().Get("Location") != "https://login.example.test/.paperboat/access/login?transaction_id=bat_test" {
		t.Fatalf("status=%d location=%s", w.Code, w.Header().Get("Location"))
	}
}

func TestAnonymousPrivateFileOrFolderLinkStartsSignInAndUnknownLinkIsNotFound(t *testing.T) {
	match, _ := browserTestMatch()
	authority := &browserAuthorityTest{}
	b := BrowserAccess{Authority: authority}
	navigation := func(host string) *http.Request {
		r := httptest.NewRequest(http.MethodGet, "https://"+host+"/", nil)
		r.Header.Set("Sec-Fetch-Mode", "navigate")
		r.Header.Set("Sec-Fetch-Dest", "document")
		return r
	}

	private := httptest.NewRecorder()
	_, finish, ok := b.authorize(private, navigation(match.Host), match, "")
	finish()
	wantSignIn := testLoginOrigin + "/.paperboat/access/login?transaction_id=bat_test"
	if ok || private.Code != http.StatusSeeOther || private.Header().Get("Location") != wantSignIn {
		t.Fatalf("private link: allowed=%v status=%d location=%q", ok, private.Code, private.Header().Get("Location"))
	}

	unknownHost := "missing.example.test"
	unknown := httptest.NewRecorder()
	b.unknownName(unknown, navigation(unknownHost), unknownHost)
	if unknown.Code != http.StatusSeeOther || unknown.Header().Get("Location") != private.Header().Get("Location") {
		t.Fatalf(
			"unknown link: status=%d location=%q, private location=%q",
			unknown.Code, unknown.Header().Get("Location"), private.Header().Get("Location"),
		)
	}

	var handoff *http.Cookie
	for _, cookie := range unknown.Result().Cookies() {
		if cookie.Name == browserHandoffCookie {
			handoff = cookie
		}
	}
	if handoff == nil {
		t.Fatal("unknown link sign-in did not set its handoff cookie")
	}
	callback := httptest.NewRequest(
		http.MethodPost,
		"https://"+unknownHost+browserCallbackPath,
		strings.NewReader("transaction_id=bat_test&handoff=bah_nothing"),
	)
	callback.Header.Set("Origin", testLoginOrigin)
	callback.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	callback.AddCookie(handoff)
	notFound := httptest.NewRecorder()
	b.unknownName(notFound, callback, unknownHost)
	if notFound.Code != http.StatusNotFound {
		t.Fatalf("unknown link callback: status=%d body=%q", notFound.Code, notFound.Body.String())
	}
}

// A gated route's app receives the server-signed visitor assertion; a visitor's own copy never survives,
// and a request without a browser decision (public route) carries none.
func TestVisitorAssertionReachesOnlyGatedApps(t *testing.T) {
	_, d := browserTestMatch()
	d.VisitorAssertion = "signed.visitor.jwt"
	gated := httptest.NewRequest("GET", "https://app.example.test/", nil)
	gated.Header.Set("Paperboat-Visitor-Assertion", "forged")
	stripPrivate(gated.Header, string(route.TunnelHTTPSWSS))
	gated = gated.WithContext(context.WithValue(gated.Context(), browserDecisionKey{}, d))
	setVisitorAssertion(gated)
	if values := gated.Header.Values("Paperboat-Visitor-Assertion"); len(values) != 1 || values[0] != "signed.visitor.jwt" {
		t.Fatalf("gated assertion = %q", values)
	}
	public := httptest.NewRequest("GET", "https://app.example.test/", nil)
	for _, name := range []string{"Paperboat-Visitor-Assertion", "Paperboat-User-Email", "paperboat_user_name"} {
		public.Header[name] = []string{"forged"}
	}
	stripPrivate(public.Header, string(route.TunnelHTTPSWSS))
	setVisitorAssertion(public)
	if len(public.Header) != 0 {
		t.Fatalf("a visitor's own names reached a public app: %v", public.Header)
	}
}

// The redirect goes to the origin the server names, whatever it is; an origin that is not an exact https one is never followed.
type loginOriginAuthority struct {
	browserAuthorityTest
	origin string
}

func (a *loginOriginAuthority) Begin(context.Context, string, string) (control.BrowserBegin, error) {
	return control.BrowserBegin{TransactionID: "bat_test", State: "nonce", ExpiresAt: time.Now().Add(time.Minute), LoginOrigin: a.origin}, nil
}

func TestBrowserBeginRedirectsToTheServersLoginOrigin(t *testing.T) {
	for origin, want := range map[string]string{
		"https://console.example.test": "https://console.example.test/.paperboat/access/login?transaction_id=bat_test",
		"":                             "", "http://console.example.test": "", "https://console.example.test/x": "", "https://u@console.example.test": "",
	} {
		b := BrowserAccess{Authority: &loginOriginAuthority{origin: origin}}
		r := httptest.NewRequest("GET", "https://app.example.test/app", nil)
		r.Header.Set("Sec-Fetch-Mode", "navigate")
		r.Header.Set("Sec-Fetch-Dest", "document")
		w := httptest.NewRecorder()
		b.begin(w, r, "app.example.test")
		if want == "" && (w.Code != 503 || w.Header().Get("Location") != "") || want != "" && (w.Code != 303 || w.Header().Get("Location") != want) {
			t.Fatalf("login origin %q: status %d location %q", origin, w.Code, w.Header().Get("Location"))
		}
	}
}

// A private temporary tunnel's open stream survives the same machine's newer carrier taking the route (it drains on the old
// one), and still closes within a poll when its viewer is revoked or its access mode changes during the drain.
func TestBrowserAuthorizationFollowsSuccessorCarrierOnlyForSameAccess(t *testing.T) {
	for _, tc := range []struct {
		name   string
		change func(*browserAuthorityTest)
	}{
		{"viewer revoked", func(a *browserAuthorityTest) { a.revoked.Store(true) }},
		{"access mode changed", func(a *browserAuthorityTest) {
			d := *a.moved.Load()
			d.Binding.Audience = "public"
			a.moved.Store(&d)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			m, d := browserTestMatch()
			a := &browserAuthorityTest{decision: d}
			b := BrowserAccess{Authority: a}
			r := httptest.NewRequest("GET", "https://"+m.Host+"/", nil)
			r.AddCookie(&http.Cookie{Name: browserEdgeCookie, Value: "token"})
			r.Header.Set("Sec-Fetch-Site", "same-origin")
			allowed, finish, ok := b.authorize(httptest.NewRecorder(), r, m, "")
			if !ok {
				t.Fatal("not admitted")
			}
			defer finish()
			successor := d
			successor.Binding.TunnelID, successor.ConnectorID, successor.SessionID = "tun_next", "con_next", "ses_next"
			successor.ProcessGeneration, successor.ConfigGeneration = d.ProcessGeneration+1, d.ConfigGeneration+1
			a.moved.Store(&successor)
			select {
			case <-allowed.Context().Done():
				t.Fatal("a newer carrier of the same route closed the draining stream")
			case <-time.After(500 * time.Millisecond):
			}
			tc.change(a)
			select {
			case <-allowed.Context().Done():
			case <-time.After(time.Second + 500*time.Millisecond):
				t.Fatal("change during the drain kept the stream open")
			}
		})
	}
}

// slowControlAuthority answers like browserAuthorityTest after delay, honouring the caller's deadline, and records how
// long each call was allowed to take.
type slowControlAuthority struct {
	browserAuthorityTest
	delay   time.Duration
	allowed []time.Duration
}

func (a *slowControlAuthority) wait(ctx context.Context) error {
	if deadline, ok := ctx.Deadline(); ok {
		a.allowed = append(a.allowed, time.Until(deadline))
	} else {
		a.allowed = append(a.allowed, 0)
	}
	select {
	case <-time.After(a.delay):
		return nil
	case <-ctx.Done():
		return &control.RequestFailure{Path: "/v1/edge/browser-access/test", Category: "transport", Err: control.ErrControlUnavailable, Cause: ctx.Err()}
	}
}
func (a *slowControlAuthority) Begin(ctx context.Context, host, path string) (control.BrowserBegin, error) {
	if err := a.wait(ctx); err != nil {
		return control.BrowserBegin{}, err
	}
	return a.browserAuthorityTest.Begin(ctx, host, path)
}
func (a *slowControlAuthority) Redeem(ctx context.Context, tx, state, handoff, host, origin string) (control.BrowserSession, error) {
	if err := a.wait(ctx); err != nil {
		return control.BrowserSession{}, err
	}
	return a.browserAuthorityTest.Redeem(ctx, tx, state, handoff, host, origin)
}

// P-02 (us-west-1 2026-12-08 16:12Z, support_7c043bec): the owner's redeem took ~4 s to reach the server, which then
// redeemed it in 26 ms, but the edge had already given up at 2 s and shown "could not check your access". A sign-in
// call to control waits as long as the control client itself (5 s), so a stall past 2 s still signs the owner in.
func TestBrowserSignInSurvivesAControlStallPastTwoSeconds(t *testing.T) {
	a := &slowControlAuthority{delay: 2300 * time.Millisecond}
	b := BrowserAccess{Authority: a}
	r := httptest.NewRequest("POST", "https://app.example.test"+browserCallbackPath, strings.NewReader("transaction_id=bat_test&handoff=bah_test"))
	r.Header.Set("Origin", testLoginOrigin)
	r.Header.Set("Cookie", "__Host-pb-handoff=bat_test.nonce")
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	b.callback(w, r, true)
	if w.Code != http.StatusSeeOther || w.Header().Get("Location") != "/app?q=1" {
		t.Fatalf("a redeem answered after 2.3 s: status=%d location=%q body=%s", w.Code, w.Header().Get("Location"), w.Body.String())
	}
	signedIn := false
	for _, c := range w.Result().Cookies() {
		signedIn = signedIn || (c.Name == browserEdgeCookie && c.Value == "session")
	}
	if !signedIn {
		t.Fatal("no edge session cookie after a slow redeem")
	}
}

// A sign-in refused for capacity (control's 429 browser_access_busy) reaches the visitor as a retryable 429, not the
// generic 503 an outage gets: on 12-08 the edge logs could not tell the two apart.
func TestBrowserSignInCapacityIsA429NotAnOutage(t *testing.T) {
	callback := func(handoff string) *httptest.ResponseRecorder {
		r := httptest.NewRequest("POST", "https://app.example.test"+browserCallbackPath, strings.NewReader("transaction_id=bat_test&handoff="+handoff))
		r.Header.Set("Origin", testLoginOrigin)
		r.Header.Set("Cookie", "__Host-pb-handoff=bat_test.nonce")
		r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		w := httptest.NewRecorder()
		(&BrowserAccess{Authority: &browserAuthorityTest{}}).callback(w, r, true)
		return w
	}
	if w := callback("bah_busy"); w.Code != http.StatusTooManyRequests || w.Header().Get("X-Paperboat-Error") != "browser_access_busy" || w.Header().Get("Retry-After") != "5" || !strings.Contains(w.Body.String(), "Too many sign-ins") {
		t.Fatalf("capacity: %d %v body %q", w.Code, w.Header(), w.Body.String())
	}
	if w := callback("bah_down"); w.Code != http.StatusServiceUnavailable || w.Header().Get("X-Paperboat-Error") != "" || !strings.Contains(w.Body.String(), "could not check your access") {
		t.Fatalf("outage: %d %v body %q", w.Code, w.Header(), w.Body.String())
	}
}

func TestBrowserSignInCallsGetTheControlTimeout(t *testing.T) {
	floor := browserSignInTimeout - 500*time.Millisecond
	a := &slowControlAuthority{}

	// begin: the navigation that starts a sign-in
	navigation := func() *http.Request {
		r := httptest.NewRequest("GET", "https://app.example.test/app?q=1", nil)
		r.Header.Set("Sec-Fetch-Mode", "navigate")
		r.Header.Set("Sec-Fetch-Dest", "document")
		return r
	}
	(&BrowserAccess{Authority: a}).begin(httptest.NewRecorder(), navigation(), "app.example.test")

	// redeem, then the switch-account link a denied account is offered (a second begin)
	r := httptest.NewRequest("POST", "https://app.example.test"+browserCallbackPath, strings.NewReader("transaction_id=bat_test&handoff=bah_denied"))
	r.Header.Set("Origin", testLoginOrigin)
	r.Header.Set("Cookie", "__Host-pb-handoff=bat_test.nonce")
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	w := httptest.NewRecorder()
	(&BrowserAccess{Authority: a}).callback(w, r, true)
	if w.Code != http.StatusForbidden {
		t.Fatalf("denied callback status=%d", w.Code)
	}
	if len(a.allowed) != 3 {
		t.Fatalf("control calls=%d, want begin, redeem, switch-account begin", len(a.allowed))
	}
	for n, allowed := range a.allowed {
		if allowed < floor || allowed > browserSignInTimeout {
			t.Fatalf("sign-in call %d may take %v, want about %v", n, allowed, browserSignInTimeout)
		}
	}

	// A slow redeem leaves the refusal page's begin only the rest of the callback's budget: the callback asks control
	// for at most browserSignInTimeout in all (an unrouted name's connection ends at 10 s, serveBrandedPage).
	slow := &slowControlAuthority{delay: 300 * time.Millisecond}
	r = httptest.NewRequest("POST", "https://app.example.test"+browserCallbackPath, strings.NewReader("transaction_id=bat_test&handoff=bah_denied"))
	r.Header.Set("Origin", testLoginOrigin)
	r.Header.Set("Cookie", "__Host-pb-handoff=bat_test.nonce")
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	(&BrowserAccess{Authority: slow}).callback(httptest.NewRecorder(), r, false)
	if len(slow.allowed) != 2 || slow.allowed[1] > browserSignInTimeout-250*time.Millisecond {
		t.Fatalf("refusal page begin may take %v after a 300 ms redeem, want the rest of one %v budget", slow.allowed, browserSignInTimeout)
	}
	// The deployment's control_timeout replaces the default.
	configured := &slowControlAuthority{}
	(&BrowserAccess{Authority: configured, SignInTimeout: 8 * time.Second}).begin(httptest.NewRecorder(), navigation(), "app.example.test")
	if len(configured.allowed) != 1 || configured.allowed[0] < 7500*time.Millisecond || configured.allowed[0] > 8*time.Second {
		t.Fatalf("configured sign-in timeout: allowed %v, want about 8s", configured.allowed)
	}
	if browserSignInTimeout < 5*time.Second {
		t.Fatalf("browserSignInTimeout=%v: a ~4 s stall on the way to the server fails a sign-in it completes", browserSignInTimeout)
	}
}
