package edgehttp

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

type lazyBodyProbe struct{ reads atomic.Int32 }

func (b *lazyBodyProbe) Read([]byte) (int, error) { b.reads.Add(1); return 0, io.EOF }
func (*lazyBodyProbe) Close() error               { return nil }

type lazyAuthorityFixture struct {
	browserAuthorityTest
	activate func(context.Context, control.BrowserAuthorizeRequest) (connectorprotocol.IngressDecision, error)
	calls    atomic.Int32
}

func (a *lazyAuthorityFixture) Activate(ctx context.Context, in control.BrowserAuthorizeRequest) (connectorprotocol.IngressDecision, error) {
	a.calls.Add(1)
	return a.activate(ctx, in)
}

func lazyRuleAndDecision(host string) (route.RouteRule, connectorprotocol.IngressDecision) {
	_, decision := browserTestMatch()
	decision.Binding.Hostname = host
	decision.Binding.Audience = "private"
	decision.IssuedAt = time.Now().UTC()
	decision.ExpiresAt = decision.IssuedAt.Add(time.Second)
	rule := route.RouteRule{
		ID: decision.Binding.RouteID, RouteID: decision.Binding.RouteID, Revision: decision.Binding.RouteGeneration, RouteGeneration: decision.Binding.RouteGeneration,
		AccountID: decision.Binding.AccountID, TunnelID: decision.Binding.TunnelID, AccessMode: "private", ResourceKind: "tunnel",
		Node: decision.EdgeNodeID, EdgeProcessEpoch: decision.EdgeProcessEpoch, ConnectorID: decision.ConnectorID, ConnectorSessionID: decision.SessionID,
		ConnectorProcessGeneration: decision.ProcessGeneration, ConfigGeneration: decision.ConfigGeneration, Kind: route.TunnelHTTPSWSS,
		MatchType: route.MatchExact, Hostname: host, PathPrefix: "/", Target: "route_binding_lazy", Protocol: "http", ObservedState: "ready",
	}
	return rule, decision
}

func newLazyPolicy(t *testing.T, registry *route.GenerationRegistry, authority *lazyAuthorityFixture, next http.Handler) *Policy {
	t.Helper()
	p, err := New(Config{BrowserAccess: &BrowserAccess{Authority: authority, LazyAuthority: authority}, PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 4096, MaxBodyBytes: 4096, Routes: registry, RequestID: func() string { return "request_lazy" }}, next)
	if err != nil {
		t.Fatal(err)
	}
	return p
}

func TestLazyActivationBeforeBodyReadAndSingleAcquireRetry(t *testing.T) {
	host := "p3000-abcdefghijklmnop.preview.example.test"
	rule, decision := lazyRuleAndDecision(host)
	registry := newTestGenerationRegistry(t)
	body := &lazyBodyProbe{}
	authority := &lazyAuthorityFixture{}
	authority.decision = decision
	authority.activate = func(_ context.Context, input control.BrowserAuthorizeRequest) (connectorprotocol.IngressDecision, error) {
		if body.reads.Load() != 0 {
			t.Fatal("application body read before activation")
		}
		if input.Host != host || input.Token != "browser-token" || input.ResourceKind != "lazy_policy" || input.ResourceID != "" || input.RouteID != "" {
			t.Fatalf("activation input=%#v", input)
		}
		if err := registry.ApplyGeneration(context.Background(), 1, []route.RouteRule{rule}, func(context.Context, []route.RouteRule) error { return nil }, time.Second); err != nil {
			t.Fatal(err)
		}
		return decision, nil
	}
	forwarded := atomic.Bool{}
	p := newLazyPolicy(t, registry, authority, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		forwarded.Store(true)
		w.WriteHeader(http.StatusNoContent)
	}))
	r := httptest.NewRequest(http.MethodPost, "https://"+host+"/submit", body)
	r.Host = host
	r.AddCookie(&http.Cookie{Name: browserEdgeCookie, Value: "browser-token"})
	r.Header.Set("Origin", "https://"+host)
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != http.StatusNoContent || !forwarded.Load() || authority.calls.Load() != 1 || body.reads.Load() != 0 {
		t.Fatalf("status=%d forwarded=%v activations=%d body_reads=%d", w.Code, forwarded.Load(), authority.calls.Load(), body.reads.Load())
	}
}

func TestLazyActivationRequiresCredentialAndCanonicalHostname(t *testing.T) {
	for _, tc := range []struct {
		name, host string
		credential bool
	}{
		{"anonymous", "p3000-abcdefghijklmnop.preview.example.test", false},
		{"ordinary preview", "ordinary.preview.example.test", true},
		{"noncanonical host", "P3000-abcdefghijklmnop.preview.example.test", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			authority := &lazyAuthorityFixture{activate: func(context.Context, control.BrowserAuthorizeRequest) (connectorprotocol.IngressDecision, error) {
				t.Fatal("unexpected activation")
				return connectorprotocol.IngressDecision{}, nil
			}}
			p := newLazyPolicy(t, newTestGenerationRegistry(t), authority, http.NotFoundHandler())
			r := httptest.NewRequest(http.MethodPost, "https://"+tc.host+"/", nil)
			r.Host = tc.host
			if tc.credential {
				r.AddCookie(&http.Cookie{Name: browserEdgeCookie, Value: "browser-token"})
			}
			w := httptest.NewRecorder()
			p.ServeHTTP(w, r)
			if authority.calls.Load() != 0 {
				t.Fatalf("activations=%d", authority.calls.Load())
			}
		})
	}
}

func TestLazyActivationCancellationLeavesBodyUnread(t *testing.T) {
	host := "p3000-abcdefghijklmnop.preview.example.test"
	body := &lazyBodyProbe{}
	authority := &lazyAuthorityFixture{activate: func(ctx context.Context, _ control.BrowserAuthorizeRequest) (connectorprotocol.IngressDecision, error) {
		<-ctx.Done()
		return connectorprotocol.IngressDecision{}, ctx.Err()
	}}
	p := newLazyPolicy(t, newTestGenerationRegistry(t), authority, http.NotFoundHandler())
	ctx, cancel := context.WithCancel(context.Background())
	r := httptest.NewRequest(http.MethodPost, "https://"+host+"/", body).WithContext(ctx)
	r.Host = host
	r.AddCookie(&http.Cookie{Name: browserEdgeCookie, Value: "browser-token"})
	done := make(chan struct{})
	go func() { p.ServeHTTP(httptest.NewRecorder(), r); close(done) }()
	for authority.calls.Load() == 0 {
		time.Sleep(time.Millisecond)
	}
	cancel()
	select {
	case <-done:
	case <-time.After(time.Second):
		t.Fatal("activation ignored cancellation")
	}
	if body.reads.Load() != 0 {
		t.Fatal("application body read while activation canceled")
	}
}

func TestLazyActivationErrorResponses(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		retry  string
	}{
		{"offline", control.ErrLazyHostOffline, 503, "1"},
		{"origin", control.ErrLazyOriginUnavailable, 502, ""},
		{"timeout", control.ErrLazyActivationTimeout, 504, ""},
		{"generation", control.ErrLazyGenerationConflict, 409, ""},
		{"capacity", control.ErrLazyCapacity, 429, "1"},
		{"forwarding", control.ErrLazyForwardingFailed, 503, ""},
		{"cooldown", control.ErrLazyCooldown, 503, "2"},
		{"browser access busy", control.ErrBrowserCapacity, 429, "5"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			r := httptest.NewRequest(http.MethodGet, "https://preview.example.test/", nil)
			w := httptest.NewRecorder()
			lazyActivationError(w, r, tc.err)
			if w.Code != tc.status || w.Header().Get("Retry-After") != tc.retry {
				t.Fatalf("status=%d retry=%q", w.Code, w.Header().Get("Retry-After"))
			}
			// #151: an offline host gets the same page as a route with no live machine, with its own code.
			if tc.err == control.ErrLazyHostOffline && (w.Header().Get("X-Paperboat-Error") != "host_offline" || !strings.Contains(w.Body.String(), "offline or reconnecting")) {
				t.Fatalf("offline page: %v %s", w.Header(), w.Body.String())
			}
			if code := map[error]string{control.ErrLazyOriginUnavailable: "upstream_unavailable", control.ErrLazyCooldown: "activation_cooldown", control.ErrBrowserCapacity: "browser_access_busy"}[tc.err]; code != "" && w.Header().Get("X-Paperboat-Error") != code {
				t.Fatalf("X-Paperboat-Error=%q, want %q", w.Header().Get("X-Paperboat-Error"), code)
			}
		})
	}
}

var (
	refMask  = regexp.MustCompile(`support_[0-9a-f-]{36}`)
	timeMask = regexp.MustCompile(`\d{4}-\d\d-\d\d \d\d:\d\d:\d\d UTC`)
	// The handoff cookie's Expires moves with the clock, so two otherwise equal answers can straddle a second.
	expiresMask = regexp.MustCompile(`Expires=[^;\]]*`)
)

// A session control does not admit at a name the edge does not serve answers exactly like a name that does not exist
// (reference and time aside), lazy preview or any other host: only control's 403 at sign-in says "no access".
func TestSignedInUnknownHostLooksLikeDeniedPrivateApp(t *testing.T) {
	const denied = "secret.custom.example.test"
	const lazy = "p3000-abcdefghijklmnop.preview.example.test"
	rule, decision := lazyRuleAndDecision(denied)
	registry := newTestGenerationRegistry(t)
	if err := registry.ApplyGeneration(context.Background(), 1, []route.RouteRule{rule}, func(context.Context, []route.RouteRule) error { return nil }, time.Second); err != nil {
		t.Fatal(err)
	}
	controlErr := control.ErrBrowserDenied
	authority := &lazyAuthorityFixture{activate: func(context.Context, control.BrowserAuthorizeRequest) (connectorprotocol.IngressDecision, error) {
		return connectorprotocol.IngressDecision{}, controlErr
	}}
	authority.decision, authority.failure = decision, control.ErrBrowserDenied
	p := newLazyPolicy(t, registry, authority, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("reached the app") }))
	get := func(host string, signedIn bool, edit ...func(*http.Request)) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "https://"+host+"/", nil)
		r.Host = host
		r.Header.Set("Sec-Fetch-Mode", "navigate")
		r.Header.Set("Sec-Fetch-Dest", "document")
		r.Header.Set("Sec-Fetch-Site", "none")
		if signedIn {
			r.AddCookie(&http.Cookie{Name: browserEdgeCookie, Value: "browser-token"})
		}
		for _, e := range edit {
			e(r)
		}
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		return w
	}
	shape := func(w *httptest.ResponseRecorder) string {
		h := w.Header().Clone()
		h.Del(referenceHeader)
		return fmt.Sprint(w.Code, expiresMask.ReplaceAllString(fmt.Sprint(h), "Expires=X"), timeMask.ReplaceAllString(refMask.ReplaceAllString(w.Body.String(), "REF"), "TIME"))
	}
	// User decision 2026-12-02: a live private app answers a visitor it does not admit with the no-access page and a
	// sign-in (how its owner opens it on another device), never "not found"; names the edge does not serve stay 404
	// and alike.
	if w := get(denied, true); w.Code != 403 || !strings.Contains(w.Body.String(), "Use a different account") || !strings.Contains(w.Body.String(), "cannot open this address") {
		t.Fatalf("denied private app: status=%d body=%s", w.Code, w.Body.String())
	}
	want := shape(get("nothing.custom.example.test", true))
	if got := shape(get(lazy, true)); got != want || !strings.Contains(want, notFoundMessage) {
		t.Fatalf("%s differs from a missing name:\n%s\n%s", lazy, got, want)
	}
	// A request the edge refuses before asking control (another site's subresource) and one with an access key are
	// answered alike for every name too.
	// Malformed credentials, a session control does not know, and an anonymous request that is no page load: the same
	// for every name.
	noPage := func(r *http.Request) { r.Header.Del("Sec-Fetch-Mode"); r.Header.Del("Sec-Fetch-Dest") }
	accessKey := func(r *http.Request) { noPage(r); r.Header.Set("Paperboat-Access-Token", "pbk_unknown") }
	dupCookie := func(r *http.Request) {
		r.Header.Add("Cookie", "__Host-pb-x=1; __Host-pb-x=2")
	}
	badKey := func(r *http.Request) { noPage(r); r.Header.Set("Paperboat-Access-Token", " padded") }
	for name, tc := range map[string]struct {
		signedIn bool
		edit     func(*http.Request)
		err      error
	}{
		"duplicate cookie":  {true, dupCookie, control.ErrBrowserDenied},
		"malformed key":     {true, badKey, control.ErrBrowserDenied},
		"anonymous no page": {false, noPage, control.ErrBrowserDenied},
		// Control answers 404 (denied) for a session token it never issued; 401 only for a real one that ended.
		"unknown session": {true, nil, control.ErrBrowserDenied},
		"unknown key":     {true, accessKey, control.ErrBrowserDenied},
	} {
		authority.failure, controlErr = tc.err, tc.err
		edit := tc.edit
		if edit == nil {
			edit = func(*http.Request) {}
		}
		// An anonymous fetch (no session, no page load) is answered before any name is looked up, and a wrong key as one: alike
		// for every name.
		if w := get(denied, tc.signedIn, edit); (w.Code == 404) != (name == "anonymous no page" || name == "unknown key") {
			t.Fatalf("%s: a live private app answered %d", name, w.Code)
		}
		if got, want := shape(get(lazy, tc.signedIn, edit)), shape(get("nothing.custom.example.test", tc.signedIn, edit)); got != want {
			t.Fatalf("%s, %s differs from a missing name:\n%s\n%s", name, lazy, got, want)
		}
	}
	authority.failure, controlErr = control.ErrBrowserDenied, control.ErrBrowserDenied
	crossSite := func(r *http.Request) {
		r.Header.Set("Sec-Fetch-Site", "cross-site")
		r.Header.Set("Sec-Fetch-Mode", "cors")
	}
	// Another site's subresource request to a live private app is refused before control is asked, with the same
	// answer a missing name gets.
	lookups := authority.browserAuthorityTest.calls.Load()
	if got, want := shape(get(denied, true, crossSite)), shape(get("nothing.custom.example.test", true, crossSite)); got != want || authority.browserAuthorityTest.calls.Load() != lookups {
		t.Fatalf("cross-site subresource to a live private app: lookups %d→%d\n%s\n%s", lookups, authority.browserAuthorityTest.calls.Load(), got, want)
	}
	for name, edit := range map[string]func(*http.Request){"cross-site": crossSite, "access key": accessKey} {
		if got, want := shape(get(lazy, true, edit)), shape(get("nothing.custom.example.test", true, edit)); got != want {
			t.Fatalf("%s, %s differs from a missing name:\n%s\n%s", name, lazy, got, want)
		}
	}
}

// Should control refuse Begin (the server answers it for every well-formed name now, as a denied sign-in), the edge
// answers a signed-out browser with the 404 page, never the 403 "no access" page this used to be.
type beginDeniedAuthority struct{ lazyAuthorityFixture }

func (*beginDeniedAuthority) Begin(context.Context, string, string) (control.BrowserBegin, error) {
	return control.BrowserBegin{}, control.ErrBrowserDenied
}

func TestSignedOutUnknownHostNavigationIs404(t *testing.T) {
	authority := &beginDeniedAuthority{}
	p, err := New(Config{BrowserAccess: &BrowserAccess{Authority: authority}, PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 4096, MaxBodyBytes: 4096, Routes: newTestGenerationRegistry(t)}, http.NotFoundHandler())
	if err != nil {
		t.Fatal(err)
	}
	r := httptest.NewRequest(http.MethodGet, "https://hello.custom.example.test/", nil)
	r.Header.Set("Sec-Fetch-Mode", "navigate")
	r.Header.Set("Sec-Fetch-Dest", "document")
	w := httptest.NewRecorder()
	p.ServeHTTP(w, r)
	if w.Code != 404 || !strings.Contains(w.Body.String(), notFoundMessage) {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
}

// A name the edge does not serve, a lazy preview control will not activate for the session or any other host: a
// signed-out page load starts sign-in, and a signed-in one shows control's answer (Lookup), so a name that exists never
// reads "not found" (user rule 2026-12-15). A machine token is no browser and keeps the plain 404.
func TestUnservedNameAsksControlAndNeverSaysNotFoundForANameThatExists(t *testing.T) {
	const lazy = "p3000-abcdefghijklmnop.preview.example.test"
	authority := &lazyAuthorityFixture{activate: func(context.Context, control.BrowserAuthorizeRequest) (connectorprotocol.IngressDecision, error) {
		return connectorprotocol.IngressDecision{}, control.ErrBrowserDenied
	}}
	p := newLazyPolicy(t, newTestGenerationRegistry(t), authority, http.HandlerFunc(func(http.ResponseWriter, *http.Request) { t.Fatal("reached the app") }))
	get := func(host string, edit func(*http.Request)) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "https://"+host+"/page", nil)
		r.Host = host
		r.Header.Set("Sec-Fetch-Mode", "navigate")
		r.Header.Set("Sec-Fetch-Dest", "document")
		edit(r)
		w := httptest.NewRecorder()
		p.ServeHTTP(w, r)
		return w
	}
	signedIn := func(r *http.Request) { r.AddCookie(&http.Cookie{Name: browserEdgeCookie, Value: "browser-token"}) }
	for _, host := range []string{lazy, "gone.custom.example.test"} {
		if w := get(host, func(*http.Request) {}); w.Code != http.StatusSeeOther || !strings.HasPrefix(w.Header().Get("Location"), testLoginOrigin+"/.paperboat/access/login?transaction_id=") {
			t.Fatalf("%s signed out: %d %v", host, w.Code, w.Header())
		}
		for name, tc := range map[string]struct {
			lookup error
			status int
			want   string
		}{
			"session ended signs in again": {&control.RequestFailure{Status: 401, Err: control.ErrBrowserUnauthenticated}, http.StatusSeeOther, ""},
			"exists, no access":            {&control.RequestFailure{Status: 403, Err: control.ErrBrowserNoAccess}, http.StatusForbidden, noAccessMessage},
			"no such name":                 {nil, http.StatusNotFound, notFoundMessage},
			"may open it, offline":         {control.ErrBrowserRouteUnavailable, http.StatusServiceUnavailable, routeUnavailableMessage},
		} {
			authority.lookup = tc.lookup
			w := get(host, signedIn)
			if w.Code != tc.status || !strings.Contains(w.Body.String(), tc.want) {
				t.Fatalf("%s, %s: %d %s", host, name, w.Code, w.Body.String())
			}
			if tc.status == http.StatusForbidden && !strings.Contains(w.Body.String(), "Use a different account") {
				t.Fatalf("%s, %s: no switch-account link: %s", host, name, w.Body.String())
			}
			if tc.status == http.StatusSeeOther && !strings.HasPrefix(w.Header().Get("Location"), testLoginOrigin+"/.paperboat/access/login?transaction_id=") {
				t.Fatalf("%s, %s: %v", host, name, w.Header())
			}
		}
		authority.lookup = &control.RequestFailure{Status: 403, Err: control.ErrBrowserNoAccess}
		if w := get(host, func(r *http.Request) {
			r.Header.Del("Sec-Fetch-Mode")
			r.Header.Del("Sec-Fetch-Dest")
			r.Header.Set("Paperboat-Access-Token", "pbk_unknown")
		}); w.Code != http.StatusNotFound {
			t.Fatalf("%s access key: %d", host, w.Code)
		}
	}
}
