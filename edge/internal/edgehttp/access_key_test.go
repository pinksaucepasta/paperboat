package edgehttp

import (
	"context"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

func TestCutAccessKeysLeavesTheRestOfTheQueryAsItWas(t *testing.T) {
	for _, c := range []struct {
		query, rest string
		keys        []string
	}{
		{"", "", nil},
		{"a=1&b=%2F+x&&c", "a=1&b=%2F+x&&c", nil},
		{"paperboat-access-token=pbk_1", "", []string{"pbk_1"}},
		{"a=%7e&paperboat-access-token=pbk_1&sig=x%2By", "a=%7e&sig=x%2By", []string{"pbk_1"}},
		{"PAPERBOAT%2Daccess-token=pbk_1&paperboat-access-token=pbk_2", "", []string{"pbk_1", "pbk_2"}},
		{"paperboat-access-token", "", []string{""}},
		{"paperboat-access-token-x=1&bad%zz=2", "paperboat-access-token-x=1&bad%zz=2", nil},
	} {
		if rest, keys := cutAccessKeys(c.query); rest != c.rest || !slices.Equal(keys, c.keys) {
			t.Errorf("%q: %q %q, want %q %q", c.query, rest, keys, c.rest, c.keys)
		}
	}
}

// keyAuthority admits one session cookie and one access key.
type keyAuthority struct {
	*browserAuthorityTest
	kinds []string
}

func (a *keyAuthority) Authorize(ctx context.Context, in control.BrowserAuthorizeRequest) (connectorprotocol.IngressDecision, error) {
	if in.GrantID == "" {
		a.kinds = append(a.kinds, in.CredentialKind+":"+in.Token)
		if in.Token != "session" && (in.CredentialKind != "access_key" || in.Token != "pbk_good") {
			return connectorprotocol.IngressDecision{}, control.ErrBrowserDenied
		}
	}
	next, err := a.browserAuthorityTest.Authorize(ctx, in)
	next.ExpiresAt = next.IssuedAt.Add(10 * time.Second) // the server's decision lifetime
	return next, err
}

// keyLink is one link, private or public, behind a whole policy, and what its app was asked.
type keyLink struct {
	host      string
	authority *keyAuthority
	policy    http.Handler
	match     route.RouteMatch
	seen      []string
}

func (l *keyLink) serve(method, target string, headers map[string]string) *httptest.ResponseRecorder {
	request := httptest.NewRequest(method, "https://"+l.host+target, strings.NewReader(""))
	request.Host, request.RemoteAddr = l.host, "198.51.100.7:4000"
	for name, value := range headers {
		request.Header.Set(name, value)
	}
	recorder := httptest.NewRecorder()
	l.policy.ServeHTTP(recorder, request)
	return recorder
}

func newKeyLink(t *testing.T, mode string, gated func() bool) *keyLink {
	match, decision := browserTestMatch()
	link := &keyLink{host: match.Host, match: match, authority: &keyAuthority{browserAuthorityTest: &browserAuthorityTest{decision: decision}}}
	rule := match.Rule
	rule.AccessMode = mode
	rule.MatchType, rule.Hostname, rule.PathPrefix, rule.Target = route.MatchExact, link.host, "/", rule.ID
	rule.Protocol, rule.OriginScheme, rule.HostID, rule.ObservedState = "http", "http", decision.Binding.HostID, "ready"
	rule.ConfigContentHash = "sha256:0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	rule.EdgeFailureDomain, rule.AssignmentID, rule.AssignmentGeneration = "region_01", "assignment_01", 1
	routes := route.NewRegistry("preview.example.test", "runtime.example.test")
	if err := routes.ApplyGeneration(context.Background(), 1, []route.RouteRule{rule}, func(context.Context, []route.RouteRule) error { return nil }, 0); err != nil {
		t.Fatal(err)
	}
	app := durablePolicyRoundTripFunc(func(request *http.Request) (*http.Response, error) {
		link.seen = append(link.seen, request.URL.RequestURI())
		for name, values := range request.Header {
			if strings.Contains(strings.Join(values, " "), "pbk_") {
				t.Errorf("the app got the key in %s", name)
			}
		}
		return &http.Response{StatusCode: http.StatusOK, Header: http.Header{"Content-Type": {"text/html"}, "Access-Control-Allow-Origin": {"*"}}, Body: io.NopCloser(strings.NewReader("<html>app</html>")), Request: request}, nil
	})
	policy, err := NewGatewayWithTransports(Config{PreviewBaseDomain: "preview.example.test", TunnelBaseDomain: "tunnels.example.test", RuntimeBaseDomain: "runtime.example.test", MaxHeaderBytes: 8192, MaxBodyBytes: 4096, Routes: routes,
		BrowserAccess:   &BrowserAccess{Authority: link.authority},
		NavigationGated: func(h string) bool { return mode == "public" && h == link.host && gated() }},
		"127.0.0.1:1", durablePolicyRoundTripFunc(func(*http.Request) (*http.Response, error) { return nil, io.EOF }), app)
	if err != nil {
		t.Fatal(err)
	}
	link.policy = policy
	return link
}

func TestAccessKeyOpensAPIsAndItsLinkNeverAPage(t *testing.T) {
	for _, mode := range []string{"private", "public"} {
		link := newKeyLink(t, mode, func() bool { return true })
		authority, serve := link.authority, link.serve
		noKey, wrongKey := http.StatusNotFound, http.StatusNotFound // a private name is never confirmed
		if mode == "public" {
			noKey, wrongKey = http.StatusUnauthorized, http.StatusForbidden
		}
		const inLink = "/hook?a=%2F&paperboat-access-token=pbk_good&b"
		key := func(extra ...string) map[string]string {
			headers := map[string]string{"Paperboat-Access-Token": "pbk_good"}
			for i := 0; i < len(extra); i += 2 {
				headers[extra[i]] = extra[i+1]
			}
			return headers
		}
		for _, c := range []struct {
			name, method, target string
			headers              map[string]string
			status               int
			app                  string // the address the app sees; "" when it must not be asked
		}{
			{"no key", "GET", "/hook", nil, noKey, ""},
			{"header", "GET", "/hook?a=1", key(), http.StatusOK, "/hook?a=1"},
			{"webhook with the key in its link", "POST", inLink, nil, http.StatusOK, "/hook?a=%2F&b"},
			{"Java's webhook, which accepts HTML", "POST", inLink, map[string]string{"Accept": "text/html, */*; q=.2"}, http.StatusOK, "/hook?a=%2F&b"},
			{"fetch from another site", "GET", inLink, map[string]string{"Sec-Fetch-Mode": "cors", "Sec-Fetch-Dest": "empty", "Sec-Fetch-Site": "cross-site", "Origin": "https://other.example.test"}, http.StatusOK, "/hook?a=%2F&b"},
			{"preflight with the key in the link", "OPTIONS", inLink, map[string]string{"Origin": "https://other.example.test", "Access-Control-Request-Method": "POST"}, http.StatusOK, "/hook?a=%2F&b"},
			{"wrong key", "GET", "/hook", map[string]string{"Paperboat-Access-Token": "pbk_bad"}, wrongKey, ""},
			{"a key twice", "GET", inLink, key(), http.StatusUnauthorized, ""},
			{"an empty key", "GET", "/hook?paperboat-access-token=", nil, http.StatusUnauthorized, ""},
			{"Java's GET, which accepts HTML", "GET", "/hook", key("Accept", "text/html, */*; q=.2"), http.StatusOK, "/hook"},
			{"the same with the key in its link", "GET", inLink, map[string]string{"Accept": "text/html, */*; q=.2"}, http.StatusOK, "/hook?a=%2F&b"},
			{"page with the header", "GET", "/", key("Sec-Fetch-Mode", "navigate", "Sec-Fetch-Dest", "document"), http.StatusOK, "/"},
			{"page with a wrong key in the header signs in", "GET", "/", map[string]string{"Paperboat-Access-Token": "pbk_bad", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}, http.StatusSeeOther, ""},
			// a browser's page load never uses the key in its link
			{"page with the key in its link", "GET", inLink, map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}, http.StatusSeeOther, ""},
			{"form post with the key in its link", "POST", inLink, map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}, noKey, ""},
			{"signed-in form post with the key in its link", "POST", inLink, map[string]string{"Cookie": browserEdgeCookie + "=session", "Origin": "https://" + link.host, "Sec-Fetch-Site": "same-origin", "Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}, http.StatusOK, "/hook?a=%2F&b"},
		} {
			link.seen, authority.kinds = nil, nil
			got := serve(c.method, c.target, c.headers)
			if got.Code != c.status || strings.Join(link.seen, " ") != c.app {
				t.Errorf("%s link, %s: %d, app saw %q; want %d %q (%s)", mode, c.name, got.Code, link.seen, c.status, c.app, got.Body.String())
			}
			if location := got.Header().Get("Location"); strings.Contains(location, "pbk_") || strings.Contains(got.Body.String(), "pbk_") {
				t.Errorf("%s link, %s: the answer repeats the key", mode, c.name)
			}
			if strings.HasPrefix(c.name, "page with the key") || strings.Contains(c.name, "form post") {
				if used := strings.Join(authority.kinds, " "); strings.Contains(used, "pbk_") {
					t.Errorf("%s link, %s: the key was used: %q", mode, c.name, used)
				}
			}
			if c.app != "" && strings.Contains(c.target, "pbk_") && got.Header().Get("Referrer-Policy") != "no-referrer" {
				t.Errorf("%s link, %s: Referrer-Policy %q", mode, c.name, got.Header().Get("Referrer-Policy"))
			}
		}
		// the page with a key in its address goes to the same address without it
		if got := serve("GET", inLink, map[string]string{"Sec-Fetch-Mode": "navigate", "Sec-Fetch-Dest": "document"}).Header().Get("Location"); got != "/hook?a=%2F&b" {
			t.Errorf("%s link: page sent to %q", mode, got)
		}
		// a preflight cannot carry a sign-in: a public link lets it through, without the app's content
		link.seen = nil
		preflight := serve("OPTIONS", "/hook", map[string]string{"Origin": "https://other.example.test", "Access-Control-Request-Method": "POST"})
		if mode == "public" && (preflight.Code != http.StatusOK || preflight.Header().Get("Access-Control-Allow-Origin") != "*" || preflight.Body.Len() != 0) {
			t.Errorf("preflight: %d %q %q", preflight.Code, preflight.Header(), preflight.Body.String())
		}
		if mode == "private" && (preflight.Code != http.StatusNotFound || len(link.seen) != 0) {
			t.Errorf("a private link answered a preflight: %d", preflight.Code)
		}
	}
}

func TestOpenRequestEndsOnceItsLinkIsClosed(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	var closed atomic.Bool
	endWhenClosed(ctx, cancel, 5*time.Millisecond, closed.Load)
	time.Sleep(30 * time.Millisecond)
	if ctx.Err() != nil {
		t.Fatal("ended while the link was open")
	}
	closed.Store(true)
	select {
	case <-ctx.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("stayed open")
	}
}

// One answer serves a key's requests until it is about to end or the route changes; a refusal is asked about again.
func TestAccessKeyAnswerIsKeptUntilTheRouteChanges(t *testing.T) {
	m, d := browserTestMatch()
	m.Rule.ViewerPolicyGeneration = d.PolicyGeneration
	authority := &keyAuthority{browserAuthorityTest: &browserAuthorityTest{decision: d}}
	b := BrowserAccess{Authority: authority}
	ask := func(key string) bool {
		r := httptest.NewRequest("GET", "https://"+m.Host+"/", nil)
		r = r.WithContext(context.WithValue(r.Context(), accessKeysContextKey{}, accessKeys{values: []string{key}}))
		_, finish, ok := b.authorize(httptest.NewRecorder(), r, m, "")
		finish()
		return ok
	}
	for range 5 {
		if !ask("pbk_good") || ask("pbk_bad") {
			t.Fatal("a good key was refused, or a wrong one admitted")
		}
	}
	if got := strings.Join(authority.kinds, " "); strings.Count(got, "pbk_good") != 1 || strings.Count(got, "pbk_bad") != 5 {
		t.Fatalf("the server was asked %q", got)
	}
	m.Rule.ViewerPolicyGeneration++ // who can open the link changed
	authority.decision.PolicyGeneration++
	if !ask("pbk_good") || strings.Count(strings.Join(authority.kinds, " "), "pbk_good") != 2 {
		t.Fatalf("the kept answer outlived the change: %q", authority.kinds)
	}
	authority.revoked.Store(true)
	r := httptest.NewRequest("GET", "https://"+m.Host+"/", nil)
	r = r.WithContext(context.WithValue(r.Context(), accessKeysContextKey{}, accessKeys{values: []string{"pbk_good"}}))
	open, finish, ok := b.authorize(httptest.NewRecorder(), r, m, "")
	if !ok {
		t.Fatal("the kept answer did not serve")
	}
	defer finish()
	select {
	case <-open.Context().Done():
	case <-time.After(5 * time.Second):
		t.Fatal("an open request outlived its deleted key")
	}
	if ask("pbk_good") {
		t.Fatal("the answer was kept after an open request learned that the key is gone")
	}
}

// A link that closes, or is found closed, while a request waits for its route does not serve that request.
func TestRequestIsRefusedWhenItsLinkClosesOnTheWay(t *testing.T) {
	asked := 0
	link := newKeyLink(t, "public", func() bool { asked++; return asked > 1 })
	if got := link.serve("GET", "/hook", nil); got.Code != http.StatusUnauthorized || len(link.seen) != 0 {
		t.Fatalf("%d, app saw %q", got.Code, link.seen)
	}
}
