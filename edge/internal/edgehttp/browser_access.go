// Package edgehttp is the edge's public and private HTTP ingress. It applies the route policy to each
// request (hostname, path, access and IP limits), forwards the request through the host carrier that
// owns the route, handles upgrades and browser access, bridges browser terminals to host output
// streams, serves the edge's error pages, and tracks the authenticated connector sessions and route
// replicas it can forward to. The edge terminates TLS for HTTPS routes only; TLS pass-through bytes
// are forwarded unchanged.
package edgehttp

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"strings"
	"time"

	runtimeadmission "github.com/pinksaucepasta/paperboat/shared/admission"

	"github.com/pinksaucepasta/paperboat/edge/internal/control"
	"github.com/pinksaucepasta/paperboat/edge/internal/route"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

const browserCallbackPath = "/.paperboat/access/callback"
const browserEdgeCookie = "__Host-pb-edge"
const browserHandoffCookie = "__Host-pb-handoff"

type BrowserAuthority interface {
	Begin(context.Context, string, string) (control.BrowserBegin, error)
	Redeem(context.Context, string, string, string, string, string) (control.BrowserSession, error)
	Authorize(context.Context, control.BrowserAuthorizeRequest) (connectorprotocol.IngressDecision, error)
	Lookup(ctx context.Context, token, host, path string) error
}

type LazyAuthority interface {
	Activate(context.Context, control.BrowserAuthorizeRequest) (connectorprotocol.IngressDecision, error)
}

// BrowserAccess is installed only after the managed hostname isolation gate.
// Tests use isolated HTTPS origins; insecure development is not a rollout mode.
type BrowserAccess struct {
	Authority     BrowserAuthority
	LazyAuthority LazyAuthority
	// NavigationGated reports a Free plan public link (set from Config.NavigationGated): its sign-in refusals say the
	// free-plan rule, since the link is no secret.
	NavigationGated func(host string) bool
	// SignInTimeout bounds each sign-in call to control (the deployment's control_timeout); zero is browserSignInTimeout.
	SignInTimeout time.Duration
	// OnFailure receives the edge's own failures in sign-in (reporting.InternalFailure); control's are reported by
	// the control client.
	OnFailure func(context.Context, error)
	// keyAnswers holds the decisions of access keys for their own life (10 s): a script's requests do not each wait for the
	// server, and a deleted key stops within that time.
	keyAnswers runtimeadmission.Kept[connectorprotocol.IngressDecision]
	// Changes tells open connections that access to their route changed.
	Changes *AccessChanges
}
type browserDecisionKey struct{}

func reservedBrowserCookie(name string) bool {
	n := strings.ToLower(name)
	return strings.HasPrefix(n, "__host-pb-") || strings.HasPrefix(n, "pb-dev-") || strings.HasPrefix(n, "paperboat_")
}
func stripBrowserRequestCredentials(h http.Header) {
	for name := range h {
		if strings.HasPrefix(strings.ToLower(name), "paperboat-") {
			h.Del(name)
		}
	}
	var cookies []string
	for _, line := range h.Values("Cookie") {
		for _, part := range strings.Split(line, ";") {
			name, _, ok := strings.Cut(strings.TrimSpace(part), "=")
			if ok && !reservedBrowserCookie(name) {
				cookies = append(cookies, strings.TrimSpace(part))
			}
		}
	}
	h.Del("Cookie")
	if len(cookies) > 0 {
		h.Set("Cookie", strings.Join(cookies, "; "))
	}
}
func stripBrowserResponseCredentials(h http.Header) {
	values := h.Values("Set-Cookie")
	h.Del("Set-Cookie")
	for _, value := range values {
		name, _, ok := strings.Cut(value, "=")
		if ok && !reservedBrowserCookie(strings.TrimSpace(name)) {
			h.Add("Set-Cookie", value)
		}
	}
	for name := range h {
		n := strings.ToLower(name)
		if strings.HasPrefix(n, "paperboat-") || strings.HasPrefix(n, "x-paperboat-") {
			h.Del(name)
		}
	}
}

func (b *BrowserAccess) validate() bool {
	return b != nil && b.Authority != nil
}

// validLoginOrigin accepts only an exact https origin: the server names the console, never the edge's own settings.
func validLoginOrigin(origin string) bool {
	u, err := url.Parse(origin)
	return err == nil && u.Scheme == "https" && u.Host != "" && u.User == nil && u.Path == "" && u.RawQuery == "" && u.Fragment == "" && u.String() == origin
}

func browserCookie(r *http.Request, name string) (string, bool) {
	var value string
	count := 0
	for _, c := range r.Cookies() {
		if c.Name == name {
			count++
			value = c.Value
		}
	}
	return value, count == 1 && value != ""
}
func browserReservedDuplicates(r *http.Request) bool {
	seen := map[string]bool{}
	for _, c := range r.Cookies() {
		if strings.HasPrefix(strings.ToLower(c.Name), "__host-pb-") {
			if seen[c.Name] {
				return true
			}
			seen[c.Name] = true
		}
	}
	return false
}
func browserSecurityHeaders(w http.ResponseWriter) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'; form-action 'none'")
	w.Header().Set("X-Content-Type-Options", "nosniff")
}
func clearBrowserHandoff(w http.ResponseWriter) {
	http.SetCookie(w, &http.Cookie{Name: browserHandoffCookie, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteNoneMode, MaxAge: -1})
}

// browserSignInTimeout bounds one sign-in call to control (begin, redeem, the switch-account link): a navigation the
// person is waiting on, not a per-request check (authorize keeps its 2 s lookup). It matches the control client's own
// timeout (control_timeout, 5 s in every deployment; BrowserAccess.SignInTimeout carries the configured value). With 2 s a ~4 s stall on the way to the server (us-west-1
// 2026-12-08 16:11Z and 16:12Z: the server redeemed in 26-134 ms, two seconds after the edge had shown the owner
// "could not check your access") failed a sign-in that the server completed. Redeem is single-use, so the edge
// waits instead of resending: a resend after a lost answer could only be refused.
const browserSignInTimeout = 5 * time.Second

func (b *BrowserAccess) signInTimeout() time.Duration {
	if b.SignInTimeout > 0 {
		return b.SignInTimeout
	}
	return browserSignInTimeout
}

// callback runs before route readiness or acquisition and never reaches an app.
// A refusal shows the no-access page when control says the name exists (403) or it is served here (live); a name
// control says does not exist (404) gets "not found".
func (b *BrowserAccess) callback(w http.ResponseWriter, r *http.Request, live bool) {
	browserSecurityHeaders(w)
	if !b.validate() {
		answerInternalFailure(w, r, b.onFailure(), "browser_access", accessCheckUnavailable, errBrowserAccessUnconfigured)
		return
	}
	if r.Method != http.MethodPost || len(r.Header.Values("Origin")) != 1 || !validLoginOrigin(r.Header.Get("Origin")) || browserReservedDuplicates(r) {
		writeErrorPage(w, 403, "This sign-in link is not valid. Open the address again to start a new sign-in.")
		return
	}
	state, ok := browserCookie(r, browserHandoffCookie)
	if !ok {
		writeErrorPage(w, 401, "This sign-in took too long. Open the address again to sign in.")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, 4096)
	if r.Header.Get("Content-Type") != "application/x-www-form-urlencoded" || r.ParseForm() != nil || len(r.PostForm) != 2 || len(r.PostForm["transaction_id"]) != 1 || len(r.PostForm["handoff"]) != 1 {
		writeErrorPage(w, 400, "This sign-in link is not valid. Open the address again to start a new sign-in.")
		return
	}
	transaction, nonce, found := strings.Cut(state, ".")
	if !found || transaction != r.PostForm.Get("transaction_id") {
		writeErrorPage(w, 403, "This sign-in link is not valid. Open the address again to start a new sign-in.")
		return
	}
	host, valid := dispatchHost(r.Host)
	if !valid || r.Host != host {
		writeErrorPage(w, 400, "This sign-in link is not valid. Open the address again to start a new sign-in.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), b.signInTimeout())
	defer cancel()
	session, err := b.Authority.Redeem(ctx, transaction, nonce, r.PostForm.Get("handoff"), host, r.Header.Get("Origin"))
	clearBrowserHandoff(w)
	// The refusal pages begin a fresh sign-in for their switch-account link within what is left of the same budget, so
	// the callback asks control for at most signInTimeout in all: a name with no route here is served on a
	// connection with a 10 s deadline (serveBrandedPage).
	if errors.Is(err, control.ErrBrowserNoAccess) || errors.Is(err, control.ErrBrowserDenied) && live {
		b.noAccessPage(ctx, w, host, b.NavigationGated != nil && b.NavigationGated(host))
		return
	}
	if errors.Is(err, control.ErrBrowserDenied) {
		b.notFoundPage(ctx, w, host)
		return
	}
	if err != nil {
		browserError(w, r, err)
		return
	}
	if session.Token == "" || !session.ExpiresAt.After(time.Now()) || !safeBrowserReturn(session.ReturnPath) {
		answerInternalFailure(w, r, b.OnFailure, "browser_session", accessCheckUnavailable, errors.New("control issued an unusable browser session"))
		return
	}
	http.SetCookie(w, &http.Cookie{Name: browserEdgeCookie, Value: session.Token, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, Expires: session.ExpiresAt})
	http.Redirect(w, r, session.ReturnPath, http.StatusSeeOther)
}

// notFoundPage answers a signed-in visitor at a name that does not exist. A name that exists but this account may not
// open, live or not, gets noAccessPage instead (control's 403, ErrBrowserNoAccess): a 404 there read as "broken". A
// name's existence is no secret (user decision 2026-12-15: the console tells anyone who tries to create it), so we
// answer as cloudflared (~/ref/cloudflared/ingress/middleware/jwtvalidator.go) and Teleport
// (~/ref/teleport/lib/web/app/handler_test.go) do: 403 for a denied user. Nothing beyond "exists, you lack access" is
// shown. "Use a different account" starts a fresh sign-in with switch=1 for the console to offer an account change;
// without a new transaction the page has no link.
func (b *BrowserAccess) notFoundPage(ctx context.Context, w http.ResponseWriter, host string) {
	b.switchAccountPage(ctx, w, host, http.StatusNotFound, "")
}

// noAccessPage answers a visitor the route does not admit: 403 with a link to sign in with another account.
func (b *BrowserAccess) noAccessPage(ctx context.Context, w http.ResponseWriter, host string, gated bool) {
	message := noAccessMessage
	if gated {
		message = freeNotListedMessage
	}
	b.switchAccountPage(ctx, w, host, http.StatusForbidden, message)
}

// switchAccountPage is an error page with status and message whose link starts a fresh sign-in (switch=1).
func (b *BrowserAccess) switchAccountPage(ctx context.Context, w http.ResponseWriter, host string, status int, message string) {
	ctx, cancel := context.WithTimeout(ctx, b.signInTimeout())
	defer cancel()
	tx, err := b.Authority.Begin(ctx, host, "/")
	if err != nil || tx.TransactionID == "" || tx.State == "" || strings.Contains(tx.TransactionID, ".") || !tx.ExpiresAt.After(time.Now()) || !validLoginOrigin(tx.LoginOrigin) {
		writeErrorPage(w, status, message)
		return
	}
	http.SetCookie(w, &http.Cookie{Name: browserHandoffCookie, Value: tx.TransactionID + "." + tx.State, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteNoneMode, Expires: tx.ExpiresAt})
	writeErrorPageLink(w, status, message, "Use a different account", tx.LoginOrigin+"/.paperboat/access/login?switch=1&transaction_id="+url.QueryEscape(tx.TransactionID))
}

// invalidCredentials answers 401 for a request whose own cookies or access token are malformed, before any name is looked
// up, so every name (existing or not) gets the same answer. It reports whether it answered.
func invalidCredentials(w http.ResponseWriter, r *http.Request) bool {
	values := requestAccessKeys(r.Context()).values
	switch {
	case browserReservedDuplicates(r):
		writeErrorPage(w, 401, "Your Paperboat sign-in cookie is not valid. Clear cookies for this site and open the address again.")
	case len(values) > 0 && (len(values) != 1 || values[0] == "" || strings.TrimSpace(values[0]) != values[0]):
		writeErrorPage(w, 401, "The access key sent with this request is not valid. Send one key, once, in the header or in the link.")
	default:
		return false
	}
	return true
}

// unknownName answers a request for a name that no route serves and that never reached the HTTP handler (the shared TLS
// listener's unknown-name page). It gives what Policy gives such a name: a signed-out page load starts sign-in, a
// signed-in one gets notFoundPage, anything else the plain 404, and the sign-in callback still runs. Keep it in step
// with the unknown-host branch of Policy.ServeHTTP, except lazy temporary tunnel activation: a name only reaches the HTTP
// handler (and so Activate) once the listener admits it, and a name admitted nowhere never could activate.
// host (the TLS server name) replaces the Host header, so begin and the callback act on the name that was reached.
func (b *BrowserAccess) unknownName(w http.ResponseWriter, r *http.Request, host string) {
	r.Host = host
	if r.URL.Path == browserCallbackPath {
		b.callback(w, r, false)
		return
	}
	r, ok := takeAccessKeys(w, r)
	if !ok || b.validate() && invalidCredentials(w, r) {
		return
	}
	token, hasSession := browserCookie(r, browserEdgeCookie)
	switch {
	case !hasSession && b.validate() && browserNavigation(r):
		b.begin(w, r, host)
	case hasSession:
		b.unservedSession(w, r, host, token)
	default:
		writeErrorPage(w, http.StatusNotFound, "")
	}
}

// unservedSession answers a request with a browser session at a name the edge cannot serve right now (no route here,
// or control refused a lazy activation): only control knows whether the name exists and this account may open it, so a
// page load asks it (Lookup). A signed-in visitor of a name that exists never reads "not found": an ended session signs
// in again, an account without access gets the no-access page, one with access the offline page. Anything but a page
// load (fetch, xhr, websocket) gets the plain 404 and no Set-Cookie it cannot use.
func (b *BrowserAccess) unservedSession(w http.ResponseWriter, r *http.Request, host, token string) {
	if !b.validate() || !browserNavigation(r) {
		writeErrorPage(w, http.StatusNotFound, "")
		return
	}
	// One budget for the lookup and the page's own sign-in: an unknown name is served on a 10 s connection deadline.
	ctx, cancel := context.WithTimeout(r.Context(), b.signInTimeout())
	defer cancel()
	err := b.Authority.Lookup(ctx, token, host, r.URL.RequestURI())
	switch {
	case errors.Is(err, control.ErrBrowserUnauthenticated):
		b.begin(w, r.WithContext(ctx), host)
	case errors.Is(err, control.ErrBrowserNoAccess):
		b.noAccessPage(ctx, w, host, b.NavigationGated != nil && b.NavigationGated(host))
	case errors.Is(err, control.ErrBrowserDenied):
		b.notFoundPage(ctx, w, host)
	case err == nil: // control never answers 200 here
		answerInternalFailure(w, r, b.OnFailure, "browser_lookup", accessCheckUnavailable, errors.New("control answered a lookup with 200"))
	default:
		browserError(w, r, err)
	}
}

func safeBrowserReturn(path string) bool {
	if len(path) == 0 || len(path) > 2048 || !strings.HasPrefix(path, "/") || strings.HasPrefix(path, "//") || strings.ContainsAny(path, "\\\r\n\x00") {
		return false
	}
	u, err := url.ParseRequestURI(path)
	return err == nil && !u.IsAbs() && u.Host == "" && u.User == nil && !strings.HasPrefix(u.Path, "//") && !strings.ContainsAny(u.Path, "\\\r\n\x00")
}
func browserNavigation(r *http.Request) bool {
	return (r.Method == http.MethodGet || r.Method == http.MethodHead) && r.Header.Get("Sec-Fetch-Mode") == "navigate" && r.Header.Get("Sec-Fetch-Dest") == "document" && !isWebSocketUpgrade(r.Header)
}

// pageLoad reports a browser page load: a navigation of a document or a frame. A client that sends no Sec-Fetch
// headers (older browsers, some embedded views) is a page load when it asks for HTML. A WebSocket upgrade, a fetch/XHR
// and every subresource are not.
func pageLoad(r *http.Request) bool {
	if isWebSocketUpgrade(r.Header) {
		return false
	}
	mode, dest := r.Header.Get("Sec-Fetch-Mode"), r.Header.Get("Sec-Fetch-Dest")
	if dest == "object" || dest == "embed" { // <object>/<embed> render the HTML as a page without a navigation
		return true
	}
	if mode != "" || dest != "" {
		return mode == "navigate" && (dest == "document" || dest == "iframe" || dest == "frame" || dest == "")
	}
	for _, accept := range r.Header.Values("Accept") {
		if strings.Contains(strings.ToLower(accept), "text/html") {
			return true
		}
	}
	return false
}

const routeUnavailableMessage = "The machine serving this address is offline or reconnecting. Reload the page when it is back."

func browserError(w http.ResponseWriter, r *http.Request, err error) {
	switch {
	case errors.Is(err, control.ErrBrowserUnauthenticated):
		writeErrorPage(w, 401, signInMessage)
	case errors.Is(err, control.ErrBrowserDenied):
		writeErrorPage(w, http.StatusNotFound, "")
	case errors.Is(err, control.ErrBrowserRouteUnavailable):
		w.Header().Set("X-Paperboat-Error", "route_unavailable")
		w.Header().Set("Retry-After", "1")
		writeErrorPage(w, http.StatusServiceUnavailable, routeUnavailableMessage)
	case errors.Is(err, control.ErrBrowserCapacity):
		w.Header().Set("X-Paperboat-Error", "browser_access_busy")
		w.Header().Set("Retry-After", "5") // control's own Retry-After for browser_access_busy
		writeErrorPage(w, http.StatusTooManyRequests, "Too many sign-ins are in progress for this address. Wait a few seconds and reload the page.")
	default:
		writeErrorPage(w, 503, accessCheckUnavailable)
	}
}

// errLazyReported is a lazy activation failure activateLazy already reported: its page is not reported again.
var errLazyReported = fmt.Errorf("lazy activation is not configured: %w", control.ErrControlUnavailable)

func lazyActivationError(w http.ResponseWriter, r *http.Request, err error) {
	if errors.Is(err, errLazyReported) {
		w = reportedPage{w}
	}
	switch {
	case errors.Is(err, control.ErrLazyGenerationConflict):
		writeErrorPage(w, http.StatusConflict, "This tunnel was just updated. Reload the page.")
	case errors.Is(err, control.ErrLazyCapacity):
		w.Header().Set("Retry-After", "1")
		writeErrorPage(w, http.StatusTooManyRequests, "Too many tunnels are starting right now. Wait a moment and reload the page.")
	case errors.Is(err, control.ErrLazyForwardingFailed):
		writeErrorPage(w, http.StatusServiceUnavailable, "The tunnel did not receive this request. Reload the page to send it again.")
	case errors.Is(err, control.ErrLazyCooldown):
		w.Header().Set("X-Paperboat-Error", "activation_cooldown")
		w.Header().Set("Retry-After", "2")
		writeErrorPage(w, http.StatusServiceUnavailable, "This tunnel did not start. Wait two seconds and reload the page.")
	case errors.Is(err, control.ErrLazyHostOffline):
		w.Header().Set("X-Paperboat-Error", "host_offline")
		w.Header().Set("Retry-After", "1")
		writeErrorPage(w, http.StatusServiceUnavailable, routeUnavailableMessage)
	case errors.Is(err, control.ErrBrowserRouteUnavailable), errors.Is(err, control.ErrBrowserCapacity):
		browserError(w, r, err)
	case errors.Is(err, control.ErrLazyOriginUnavailable):
		// The same page as a forwarded request whose app does not answer (502, as cloudflared and zrok answer it).
		w.Header().Set("X-Paperboat-Error", "upstream_unavailable")
		writeErrorPage(w, http.StatusBadGateway, upstreamUnavailableMessage)
	case errors.Is(err, control.ErrLazyActivationTimeout), errors.Is(err, context.DeadlineExceeded):
		writeErrorPage(w, http.StatusGatewayTimeout, "This tunnel took too long to start. Reload the page to try again.")
	default:
		writeErrorPage(w, http.StatusServiceUnavailable, "This tunnel could not start. Wait a moment and reload the page.")
	}
}

const accessCheckUnavailable = "Paperboat could not check your access just now. Wait a moment and reload the page."

var errBrowserAccessUnconfigured = errors.New("browser access has no authority")

// onFailure is OnFailure on a BrowserAccess that may be nil.
func (b *BrowserAccess) onFailure() func(context.Context, error) {
	if b == nil {
		return nil
	}
	return b.OnFailure
}

func (b *BrowserAccess) lazyAuthority() LazyAuthority {
	if b == nil {
		return nil
	}
	if b.LazyAuthority != nil {
		return b.LazyAuthority
	}
	authority, _ := b.Authority.(LazyAuthority)
	return authority
}

func (b *BrowserAccess) activateLazy(ctx context.Context, host, token string) error {
	authority := b.lazyAuthority()
	if authority == nil {
		if report := b.onFailure(); report != nil {
			report(ctx, reporting.InternalFailure{Stage: "browser_lazy", Err: errors.New("lazy activation is not configured")})
			return errLazyReported
		}
		return control.ErrControlUnavailable
	}
	_, err := authority.Activate(ctx, control.BrowserAuthorizeRequest{Token: token, Host: host, ResourceKind: "lazy_policy"})
	return err
}
func (b *BrowserAccess) begin(w http.ResponseWriter, r *http.Request, host string) {
	browserSecurityHeaders(w)
	if !browserNavigation(r) {
		writeErrorPage(w, 401, signInMessage)
		return
	}
	path := r.URL.RequestURI()
	if !safeBrowserReturn(path) {
		writeErrorPage(w, 400, "This address cannot be opened after sign-in. Open the app address directly.")
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), b.signInTimeout())
	defer cancel()
	tx, err := b.Authority.Begin(ctx, host, path)
	if err != nil {
		browserError(w, r, err)
		return
	}
	if tx.TransactionID == "" || tx.State == "" || strings.Contains(tx.TransactionID, ".") || !tx.ExpiresAt.After(time.Now()) || !validLoginOrigin(tx.LoginOrigin) {
		answerInternalFailure(w, r, b.OnFailure, "browser_begin", accessCheckUnavailable, errors.New("control issued an unusable sign-in transaction"))
		return
	}
	http.SetCookie(w, &http.Cookie{Name: browserHandoffCookie, Value: tx.TransactionID + "." + tx.State, Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteNoneMode, Expires: tx.ExpiresAt})
	http.Redirect(w, r, tx.LoginOrigin+"/.paperboat/access/login?transaction_id="+url.QueryEscape(tx.TransactionID), http.StatusSeeOther)
}

// A decision on a newer route generation than the active rule (a route update the edge has not activated yet) still serves it:
// audience, policy, carrier and tunnel must match exactly, so it widens nothing. An older decision never serves a newer rule.
func browserDecisionMatches(d connectorprotocol.IngressDecision, m route.RouteMatch) bool {
	r := m.Rule
	id := ruleRouteID(r)
	generation := r.RouteGeneration
	if generation == 0 {
		generation = r.Revision
	}
	return d.Validate(time.Now().UTC()) == nil && d.Binding.Hostname == m.Host && d.Binding.RouteID == id && d.Binding.RouteGeneration >= generation && d.Binding.AccountID == r.AccountID && d.Binding.TunnelID == r.TunnelID && d.Binding.Audience == r.AccessMode && (r.ViewerPolicyGeneration == 0 || d.PolicyGeneration == r.ViewerPolicyGeneration) && d.EdgeNodeID == r.Node && d.EdgeProcessEpoch == r.EdgeProcessEpoch && d.ConnectorID == r.ConnectorID && d.SessionID == r.ConnectorSessionID && d.ProcessGeneration == r.ConnectorProcessGeneration && d.ConfigGeneration == r.ConfigGeneration
}

// authorize owns one request's refresh loop. Context cancellation closes the
// transport's body and upgraded stream; permission is never cached across users. refusal is what a script that may not
// open the link reads ("" for a private link: the default says nothing about it).
func (b *BrowserAccess) authorize(w http.ResponseWriter, r *http.Request, m route.RouteMatch, refusal string) (*http.Request, func(), bool) {
	if !b.validate() {
		answerInternalFailure(w, r, b.onFailure(), "browser_access", accessCheckUnavailable, errBrowserAccessUnconfigured)
		return r, func() {}, false
	}
	if invalidCredentials(w, r) {
		return r, func() {}, false
	}
	token, ok := browserCookie(r, browserEdgeCookie)
	withKey := false
	if keys := requestAccessKeys(r.Context()).values; len(keys) > 0 {
		token, ok, withKey = keys[0], true, true
	}
	if !ok {
		// Only a page load can sign in. Anything else gets what a name that does not exist gets: a 401 here would tell
		// an anonymous caller which private names exist.
		if browserNavigation(r) {
			b.begin(w, r, m.Host)
		} else {
			writeErrorPage(w, http.StatusNotFound, "")
		}
		return r, func() {}, false
	}
	// These checks answer before control is asked, so they answer a name that does not exist alike (404): a 403 here
	// would tell a signed-in visitor which private names exist.
	if !withKey && crossSiteSubresource(r, m.Host) {
		writeErrorPage(w, http.StatusNotFound, "")
		return r, func() {}, false
	}
	if !withKey && (r.Method != http.MethodGet && r.Method != http.MethodHead && r.Method != http.MethodOptions || isWebSocketUpgrade(r.Header)) {
		if len(r.Header.Values("Origin")) != 1 || r.Header.Get("Origin") != "https://"+m.Host {
			writeErrorPage(w, http.StatusNotFound, "")
			return r, func() {}, false
		}
	}
	kind := m.Rule.ResourceKind
	if kind == "" {
		kind = "tunnel"
	}
	id := ruleRouteID(m.Rule)
	input := control.BrowserAuthorizeRequest{Token: token, Host: m.Host, ResourceKind: kind, ResourceID: browserResourceID(m.Rule), RouteID: id}
	if withKey {
		input.CredentialKind = "access_key"
	}
	var d connectorprotocol.IngressDecision
	var err error
	answer, kept := "", false
	asked := b.Changes.seen()
	if withKey {
		answer = keptKeyAnswer(input)
		// A changed route, carrier or access setting reaches this edge with the route: the kept answer no longer matches it.
		if d, kept = b.keyAnswers.Get(answer); kept && !browserDecisionMatches(d, m) {
			b.keyAnswers.Drop(answer)
			kept = false
		}
	}
	if !kept {
		lookup, stop := context.WithTimeout(r.Context(), 2*time.Second)
		d, err = b.Authority.Authorize(lookup, input)
		stop()
	}
	// A real session that ended (it ran out, or the console session under it was replaced by a new sign-in) answers
	// 401: a page load drops the dead cookie and signs in again. Control answers 401 only for a grant it issued, so a
	// made-up cookie still gets what a missing name gets.
	if errors.Is(err, control.ErrBrowserUnauthenticated) && !withKey && browserNavigation(r) {
		http.SetCookie(w, &http.Cookie{Name: browserEdgeCookie, Value: "", Path: "/", Secure: true, HttpOnly: true, SameSite: http.SameSiteLaxMode, MaxAge: -1})
		b.begin(w, r, m.Host)
		return r, func() {}, false
	}
	// User decision 2026-12-02: a visitor a live route does not admit (signed out, another account, removed from its
	// list) gets the no-access page with a sign-in, never "not found": that is how an owner opens it on another device.
	if errors.Is(err, control.ErrBrowserDenied) || errors.Is(err, control.ErrBrowserUnauthenticated) {
		if withKey && browserNavigation(r) { // a page load whose key is refused signs in like one without a key
			none := accessKeys{inLink: requestAccessKeys(r.Context()).inLink}
			return b.authorize(w, r.WithContext(context.WithValue(r.Context(), accessKeysContextKey{}, none)), m, refusal)
		}
		if withKey && refusal == "" { // a wrong key must not tell which private names exist
			writeErrorPage(w, http.StatusNotFound, "")
		} else if withKey || !browserNavigation(r) {
			writeErrorPage(w, http.StatusForbidden, refusal)
		} else {
			b.noAccessPage(r.Context(), w, m.Host, b.NavigationGated != nil && b.NavigationGated(m.Host))
		}
		return r, func() {}, false
	}
	if err != nil {
		browserError(w, r, err)
		return r, func() {}, false
	}
	if !browserDecisionMatches(d, m) { // the route's carrier moved since this edge's last pull: retryable
		writeErrorPage(w, http.StatusServiceUnavailable, retryMessage)
		return r, func() {}, false
	}
	if withKey && !kept {
		b.keyAnswers.Put(answer, d, d.ExpiresAt)
		if b.Changes.seen() != asked {
			b.keyAnswers.Drop(answer)
		}
	}
	lease, err := runtimeadmission.Admit(r.Context(), d.ExpiresAt, nil)
	if err != nil {
		browserError(w, r, err)
		return r, func() {}, false
	}
	ctx := context.WithValue(lease.Context(), browserDecisionKey{}, d)
	input.GrantID, input.Token = d.GrantID, ""
	notices, stopNotices := b.Changes.watch(id)
	fresh := b.Changes.seen() == asked
	stopWatch := lease.PollNotified(notices, func(check context.Context) error {
		if fresh { // Poll starts with a check; this request was just admitted, and nothing changed since it asked
			fresh = false
			return nil
		}
		next, e := b.Authority.Authorize(check, input)
		if errors.Is(e, control.ErrBrowserDenied) || errors.Is(e, control.ErrBrowserUnauthenticated) {
			b.keyAnswers.Drop(answer)
			return runtimeadmission.ErrRevoked
		}
		if e != nil {
			return e
		}
		// Only the carrier may differ: a replaced carrier's open streams finish on it while its
		// superseded admission lasts (datacarrier/superseded.go); a changed route, access mode, policy or viewer revokes at once.
		if next.Validate(time.Now().UTC()) != nil || !d.SameAccess(next) {
			return runtimeadmission.ErrRevoked
		}
		d = next
		return nil
	})
	return r.WithContext(ctx), func() { lease.Close(); stopWatch(); stopNotices() }, true
}

func hasBrowserDecision(ctx context.Context, m route.RouteMatch) bool {
	d, ok := ctx.Value(browserDecisionKey{}).(connectorprotocol.IngressDecision)
	return ok && browserDecisionMatches(d, m)
}

// crossSiteSubresource rejects cookie-authorized requests that another site, or
// another tunnel host sharing this registrable domain, started without a
// top-level navigation. Without a public-suffix listing those hosts are
// same-site, so SameSite=Lax alone does not separate them. A request without
// Sec-Fetch-Site (old browsers, scripts) is not proven same-site: it passes only
// when its Origin, or else its Referer, names this host.
func crossSiteSubresource(r *http.Request, host string) bool {
	switch r.Header.Get("Sec-Fetch-Site") {
	case "same-origin", "none":
		return false
	case "same-site", "cross-site":
		return r.Header.Get("Sec-Fetch-Mode") != "navigate" || r.Header.Get("Sec-Fetch-Dest") != "document" || (r.Method != http.MethodGet && r.Method != http.MethodHead)
	}
	if origin := r.Header.Values("Origin"); len(origin) > 0 {
		return len(origin) != 1 || origin[0] != "https://"+host
	}
	ref, err := url.Parse(r.Header.Get("Referer"))
	return err != nil || ref.Scheme != "https" || !strings.EqualFold(ref.Host, host)
}

// ruleRouteID is the server's id of the route a rule serves.
func ruleRouteID(rule route.RouteRule) string {
	if rule.RouteID != "" {
		return rule.RouteID
	}
	return rule.ID
}

// browserResourceID is the resource a browser session is bound to: the tunnel for a route that rides a
// runtime carrier (TunnelID then names the carrier), otherwise TunnelID.
func browserResourceID(rule route.RouteRule) string {
	if rule.ResourceID != "" {
		return rule.ResourceID
	}
	return rule.TunnelID
}
