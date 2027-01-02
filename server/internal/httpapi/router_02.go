package httpapi

import (
	"bufio"
	"context"
	"errors"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/ratelimit"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	runtimewire "github.com/pinksaucepasta/paperboat/shared/runtimeattachment"
	"log/slog"
	"math"
	"net"
	"net/http"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/google/uuid"
	serverdiagnostics "github.com/pinksaucepasta/paperboat/server/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/server/internal/environment"
	"github.com/pinksaucepasta/paperboat/server/internal/supportreport"
	"github.com/pinksaucepasta/paperboat/shared/storedfiles"
	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"
)

func recoverer(logger *slog.Logger, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		defer func() {
			if value := recover(); value != nil {
				writePanicError(w, r, logger, value)
			}
		}()
		next.ServeHTTP(w, r)
	})
}

func timeout(duration time.Duration, logger *slog.Logger, next http.Handler) http.Handler {
	if duration <= 0 {
		return next
	}
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if isStreamingRoute(r) {
			next.ServeHTTP(w, r)
			return
		}

		limit := duration
		if r.URL.Path == githubCallbackPath {
			limit = max(limit, githubConnectTimeout)
		}
		if vaultBodyLimit(r.URL.Path) > 0 {
			limit = max(limit, vaultBodyTime(r))
		}
		ctx, cancel := context.WithTimeout(r.Context(), limit)
		defer cancel()

		tw := newTimeoutResponseWriter(w)
		results := make(chan handlerResult, 1)
		go func() {
			defer func() {
				if value := recover(); value != nil {
					results <- handlerResult{panicValue: value, panicStack: sentry.NewStacktrace()}
					return
				}
				results <- handlerResult{}
			}()
			next.ServeHTTP(tw, r.WithContext(ctx))
		}()

		var result handlerResult
		select {
		case result = <-results:
		case <-ctx.Done():
		}
		// A handler can return because its deadline expired. Completion and
		// cancellation may both be ready; that must not produce an empty 200.
		if err := ctx.Err(); err != nil {
			if errors.Is(err, context.Canceled) {
				// The caller hung up. With nothing sent, say so: left alone, the end line read as an empty 200.
				if tw.markTimedOut() {
					w.WriteHeader(statusClientClosedRequest)
				}
				return
			}
			if tw.markTimedOut() {
				writeError(w, r, http.StatusServiceUnavailable, "provider_unavailable", "Request timed out.", err)
			}
			return
		}
		if result.panicValue != nil {
			writePanicError(w, r, logger, result.panicValue, result.panicStack)
		}

	})
}

// Finishing a GitHub connect creates and fills the config repository, many calls to GitHub in one request: the
// ordinary request timeout cut a connect that was succeeding.
const (
	githubCallbackPath   = "/v1/github/oauth/callback"
	githubConnectTimeout = time.Minute
)

func isReleaseDownload(r *http.Request) bool {
	if r.Method != http.MethodGet {
		return false
	}
	return strings.HasPrefix(r.URL.Path, "/tuf/") || strings.HasPrefix(r.URL.Path, "/helper-releases/tuf/")
}

// streamingRoutePath matches the GET routes that hold a response or socket open by design: the tunnel
// event stream and the edge's browser-terminal control socket. Each one bounds its own lifetime.
var streamingRoutePath = regexp.MustCompile(`^/v1/(tunnels/[^/]+/events|edge/browser-terminal/control)$`)

// isStreamingRoute reports whether r is on the streaming allow-list, the only routes that skip the request
// timeout. Request headers never decide it: an ordinary route asked for text/event-stream or an upgrade is
// still a request that must finish within the request timeout.
func isStreamingRoute(r *http.Request) bool {
	if r.Method == http.MethodGet && r.URL.Path == MachineListEventsPath {
		return true // held up to machineevents.MaxInventoryWait
	}
	if r.Method == http.MethodGet && streamingRoutePath.MatchString(r.URL.Path) {
		// An event route streams only when asked for its event-stream representation; its JSON
		// representation is an ordinary request and keeps the request timeout.
		return !strings.HasSuffix(r.URL.Path, "/events") || acceptsEventStream(r)
	}
	// The edge's tunnel-change pull is held up to its wait limit for a change.
	return (r.Method == http.MethodPost && isMachineEventsWait(r.URL.Path)) || isReleaseDownload(r) || (r.Method == http.MethodPost && r.URL.Path == runtimewire.EdgeTunnelChangesPath)
}

// acceptsEventStream reports whether the client asked for a text/event-stream representation. It picks the
// representation of an event route only; it never changes the timeout.
func acceptsEventStream(r *http.Request) bool {
	for _, accept := range r.Header.Values("Accept") {
		for _, part := range strings.Split(accept, ",") {
			mediaType := strings.TrimSpace(strings.SplitN(part, ";", 2)[0])
			if mediaType == "text/event-stream" {
				return true
			}
		}
	}
	return false
}

// vaultBodyTime is how long a request that carries a place's variables may take, by the size it announces.
func vaultBodyTime(r *http.Request) time.Duration {
	return vaultprotocol.UploadTime(min(r.ContentLength, vaultBodyLimit(r.URL.Path)))
}

// allowVaultBodyTime reads the body past the server-wide ReadTimeout; call it only after authentication.
func allowVaultBodyTime(w http.ResponseWriter, r *http.Request) {
	_ = http.NewResponseController(w).SetReadDeadline(time.Now().Add(vaultBodyTime(r)))
}

// vaultSmallBody is the size up to which a body of variables needs no turn: what the other ENV routes take.
const vaultSmallBody = 2 << 20

// vaultUploadsPerAccount is how many large bodies of variables one account sends to this server at once. Two, so
// that a retry does not wait for the connection it replaces.
const vaultUploadsPerAccount = 2

type vaultUploadTurns struct {
	turns chan struct{}
	users int
}

var (
	vaultUploadsMu sync.Mutex
	vaultUploads   = map[string]*vaultUploadTurns{}
)

// admitVaultUpload gives a signed-in account's body of variables its longer time. A large one waits for one of the
// account's own turns, so no account holds up another or fills the server's memory. It is false when the request ended.
func admitVaultUpload(w http.ResponseWriter, r *http.Request, account string) (release func(), ok bool) {
	allowVaultBodyTime(w, r)
	if r.ContentLength >= 0 && r.ContentLength <= vaultSmallBody {
		return func() {}, true
	}
	vaultUploadsMu.Lock()
	own := vaultUploads[account]
	if own == nil {
		own = &vaultUploadTurns{turns: make(chan struct{}, vaultUploadsPerAccount)}
		vaultUploads[account] = own
	}
	own.users++
	vaultUploadsMu.Unlock()
	leave := func() {
		vaultUploadsMu.Lock()
		defer vaultUploadsMu.Unlock()
		if own.users--; own.users == 0 {
			delete(vaultUploads, account)
		}
	}
	select {
	case own.turns <- struct{}{}:
		return func() { <-own.turns; leave() }, true
	case <-r.Context().Done():
		leave()
		return nil, false
	}
}

// vaultBodyLimit is the body limit of a route that carries a place's variables, 0 for every other route.
func vaultBodyLimit(path string) int64 {
	switch {
	case strings.HasPrefix(path, "/v1/environment/teams/") && strings.HasSuffix(path, "/rotate"):
		return int64(vaultprotocol.TeamRotateBytes(environment.MaximumVaultTeamMembers()))
	case strings.HasPrefix(path, "/v1/environment/scopes/") && strings.HasSuffix(path, "/records"), strings.HasPrefix(path, "/v1/environment/rotate-personal/"):
		return environment.MaximumVaultRecordsBodyBytes
	}
	return 0
}

func bodyLimit(limit int64, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requestLimit := limit
		if vault := vaultBodyLimit(r.URL.Path); vault > 0 {
			requestLimit = vault
		} else if strings.HasPrefix(r.URL.Path, "/v1/environment-") || strings.Contains(r.URL.Path, "/environment-manifests/") {
			requestLimit = 3 << 20
		} else if strings.HasPrefix(r.URL.Path, "/v1/environment/") {
			requestLimit = 2 << 20
		} else if strings.Contains(r.URL.Path, "/recording-key") || strings.Contains(r.URL.Path, "/recipes") || strings.Contains(r.URL.Path, "/env-vaults") {
			requestLimit = 4 << 20 // a key sealed to 1,000 people or machines; each route has its own lower bound
		}
		if strings.HasPrefix(r.URL.Path, "/v1/team-inbox/") {
			requestLimit = storedfiles.MaxMetadataBytes // the parts and 128 machines' keys of files that wait
		}
		if r.Body != nil && requestLimit > 0 {
			r.Body = http.MaxBytesReader(w, r.Body, requestLimit)
		}
		next.ServeHTTP(w, r)
	})
}

func cors(allowedOrigins []string, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		origin := r.Header.Get("Origin")
		if origin != "" && slices.Contains(allowedOrigins, origin) {
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Credentials", "true")
			w.Header().Set("Access-Control-Expose-Headers", "Support-Reference, Request-Id, Correlation-Id, Retry-After, Paperboat-Commit-Position")
			w.Header().Set("Access-Control-Allow-Headers", "Authorization, Content-Type, Support-Reference, Correlation-Id, Idempotency-Key, If-Match, If-None-Match, X-CSRF-Token, Operator-Target, Operator-Reason, Paperboat-Commit-Position")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, PUT, PATCH, DELETE, OPTIONS")
		}
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func secureHeaders(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("X-Frame-Options", "DENY")
		w.Header().Set("Referrer-Policy", "no-referrer")
		w.Header().Set("Content-Security-Policy", "default-src 'none'; frame-ancestors 'none'")
		next.ServeHTTP(w, r)
	})
}

func writePanicError(w http.ResponseWriter, r *http.Request, logger *slog.Logger, value any, stacks ...*sentry.Stacktrace) {
	stack := sentry.NewStacktrace()
	if len(stacks) > 0 {
		stack = stacks[0]
	}
	httpaccess.NoteCode(r.Context(), "panic")
	captureSupportFailure(r, 500, "panic", stack, supportreport.ErrPanic)
	// The panic is already captured with its initiating stack; do not report a
	// second generic internal_error from the response writer.
	writeJSON(w, http.StatusInternalServerError, ErrorResponse{Error: APIError{Code: "internal_error", Message: "Internal server error.", RequestID: requestIDFromContext(r.Context()), SupportReference: supportReference(r.Context()), Details: map[string]any{}}})
}

type statusRecorder struct {
	http.ResponseWriter
	status int
	bytes  int64 // response body bytes written, for the access log
	// ctx is the request's: a server error written after the client hung up is that, not an outage.
	ctx context.Context
	// hijacked marks a connection the handler took over (a websocket): its duration is not the request's.
	hijacked atomic.Bool
}

func (r *statusRecorder) Hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, buffer, err := http.NewResponseController(r.ResponseWriter).Hijack()
	if err == nil {
		r.hijacked.Store(true)
	}
	return conn, buffer, err
}

func (r *statusRecorder) WriteHeader(status int) {
	if status >= 500 && r.ctx != nil && errors.Is(r.ctx.Err(), context.Canceled) {
		status = statusClientClosedRequest
	}
	r.status = status
	r.ResponseWriter.WriteHeader(status)
}

func (r *statusRecorder) Write(p []byte) (int, error) {
	n, err := r.ResponseWriter.Write(p)
	r.bytes += int64(n)
	return n, err
}

func (r *statusRecorder) Flush() {
	if flusher, ok := r.ResponseWriter.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (r *statusRecorder) FlushError() error {
	if flusher, ok := r.ResponseWriter.(interface{ FlushError() error }); ok {
		return flusher.FlushError()
	}
	r.Flush()
	return nil
}

func (r *statusRecorder) Unwrap() http.ResponseWriter {
	return r.ResponseWriter
}

type handlerResult struct {
	panicStack *sentry.Stacktrace
	panicValue any
}

type timeoutResponseWriter struct {
	dst      http.ResponseWriter
	header   http.Header
	mu       sync.Mutex
	started  bool
	timedOut bool
}

func newTimeoutResponseWriter(dst http.ResponseWriter) *timeoutResponseWriter {
	return &timeoutResponseWriter{
		dst:    dst,
		header: make(http.Header),
	}
}

func (w *timeoutResponseWriter) Header() http.Header {
	return w.header
}

func (w *timeoutResponseWriter) WriteHeader(status int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timedOut || w.started {
		return
	}
	w.started = true
	copyHeader(w.dst.Header(), w.header)
	w.dst.WriteHeader(status)
}

func (w *timeoutResponseWriter) Write(b []byte) (int, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timedOut {
		return 0, context.DeadlineExceeded
	}
	if !w.started {
		w.started = true
		copyHeader(w.dst.Header(), w.header)
	}
	return w.dst.Write(b)
}

func (w *timeoutResponseWriter) Flush() {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.timedOut {
		return
	}
	w.started = true
	copyHeader(w.dst.Header(), w.header)
	if flusher, ok := w.dst.(http.Flusher); ok {
		flusher.Flush()
	}
}

func (w *timeoutResponseWriter) markTimedOut() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.started {
		w.timedOut = true
		return false
	}
	w.timedOut = true
	return true
}

func (w *timeoutResponseWriter) Unwrap() http.ResponseWriter {
	return w.dst
}

var errFlusherUnsupported = errors.New("response writer does not support flushing")

func (w *timeoutResponseWriter) FlushError() error {
	if _, ok := w.dst.(http.Flusher); !ok {
		return errFlusherUnsupported
	}
	w.Flush()
	return nil
}

func copyHeader(dst, src http.Header) {
	for key, values := range src {
		dst.Del(key)
		for _, value := range values {
			dst.Add(key, value)
		}
	}
}

func requestIDFromContext(ctx context.Context) string {
	return serverdiagnostics.RequestID(ctx)
}

func newRequestID() string { return "request_" + uuid.NewString() }

// markResendable gives proof verification the request's Idempotency-Key: a repeated proof nonce is
// accepted only with the same key it was first used with.
func markResendable(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if key := r.Header.Get("Idempotency-Key"); key != "" {
			r = r.WithContext(db.WithResendableRequest(r.Context(), key))
		}
		next.ServeHTTP(w, r)
	})
}

// signInRoutes present a credential before anyone is signed in. CLI device-token polling is not
// here: it is bounded by its device code and the database limit in auth.DeviceService.
var signInRoutes = map[string]bool{
	"GET /v1/auth/workos/state":        true,
	"POST /v1/auth/workos/callback":    true,
	"GET /v1/auth/teams":               true,
	"POST /v1/auth/device/authorize":   true,
	"POST /v1/auth/device/cancel":      true,
	"POST /v1/auth/api-token-sessions": true,
	"POST /v1/operator/login":          true,
	"POST /v1/operator/setup":          true,
	// Second-factor codes are guessable at six digits, so they are limited like passwords.
	"POST /v1/operator/mfa/verify":          true,
	"POST /v1/operator/mfa/enroll/confirm":  true,
	"POST /v1/operator/mfa/recovery-codes":  true,
	"POST /v1/operator/mfa/replace":         true,
	"POST /v1/operator/mfa/replace/confirm": true,
	"POST /v1/operator/password":            true,
	// Sign-in with this server's own accounts (own_accounts_handlers.go): every attempt at a password, a code or a link.
	"POST /v1/auth/password/sign-in":             true,
	"POST /v1/auth/password/sign-up":             true,
	"POST /v1/auth/password/forgot":              true,
	"PUT /v1/auth/password":                      true,
	"POST /v1/auth/links/inspect":                true,
	"POST /v1/auth/links/use":                    true,
	"POST /v1/auth/second-factor/verify":         true,
	"POST /v1/auth/second-factor/setup/confirm":  true,
	"POST /v1/auth/second-factor/recovery-codes": true,
	"POST /v1/auth/second-factor/turn-off":       true,
	"POST /v1/auth/passkeys/sign-in":             true,
	"POST /v1/auth/passkeys/start":               true,
	"POST /v1/operator/passkeys/sign-in":         true,
	"POST /v1/operator/passkeys/start":           true,
	"POST /oauth2/register":                      true,
	"GET /oauth2/authorize":                      true,
	"POST /oauth2/token":                         true,
	"POST /oauth2/revoke":                        true,
	// Each try asks GitHub whose the pasted token is.
	"POST /v1/github/accounts": true,
	// Each join with a good token makes this server dial an address.
	"POST /v1/selfhost/join": true, "POST /v1/selfhost/installation/join": true, "POST /v1/selfhost/installation/node": true, "POST /v1/selfhost/installation/pages": true,
}

// pageLimitedRoutes are asked when a sign-in page opens. They prove nothing, so they count apart from the tries.
var pageLimitedRoutes = map[string]bool{
	"POST /v1/auth/passkeys/sign-in/start":     true,
	"POST /v1/operator/passkeys/sign-in/start": true,
}

// failureLimitedRoutes exchange a secret (enrollment token, pairing verifier, join code) before
// anyone is signed in. Only rejected attempts use up the network's budget, so a fleet behind one
// NAT enrolling or renewing is not throttled; guessing is (OWASP Authentication Cheat Sheet,
// "Protect Against Automated Attacks"; same Check-then-Allow-on-failure shape as apiTokenAuth).
var failureLimitedRoutes = map[string]bool{
	"POST /v1/machines/pairings":              true,
	"POST /v1/machines/pairings/owner":        true,
	"POST /v1/machines/pairings/installation": true,
	"POST /v1/helper-enrollments":             true,
	"POST /v1/helper-identity-renewals":       true,
	"POST /v1/auth/recipe-sessions":           true,
}

// secretProvenRefusals are refusals only a caller holding a real secret can get: the server found
// the enrollment token or pairing verifier by its hash and it was pending, used, expired or denied.
// A guessed secret matches nothing and still gets invalid/unavailable, which is charged, so
// guessing stays limited. Without this, ~20 machines polling approval_pending every 2 s behind one
// NAT used up the budget and their pairing was refused with 429.
var secretProvenRefusals = map[string]bool{
	"user_machine_approval_pending": true,
	"user_machine_pairing_denied":   true,
	"user_machine_pairing_expired":  true,
	"enrollment_token_used":         true,
	"enrollment_token_expired":      true,
}

// signInLimited covers the routes above, the providers', a team's company sign-in and setup link, and a team's pasted GitHub token, whose path carries the team's id.
func signInLimited(r *http.Request) bool {
	team, ok := strings.CutPrefix(r.URL.Path, "/v1/teams/")
	return signInRoutes[r.Method+" "+r.URL.Path] || strings.HasPrefix(r.URL.Path, "/v1/auth/providers/") || strings.HasPrefix(r.URL.Path, "/v1/auth/teams/") || r.Method != http.MethodGet && strings.HasPrefix(r.URL.Path, "/v1/setup-link") ||
		ok && r.Method == http.MethodPost && strings.HasSuffix(team, "/config-repositories")
}

type refusalCodeKey struct{}

// failureLimited covers the routes above plus the guest terminal join-code and ticket routes,
// whose path carries a session id: guesses must not spread across sessions.
func failureLimited(r *http.Request) bool {
	if failureLimitedRoutes[r.Method+" "+r.URL.Path] {
		return true
	}
	rest, ok := strings.CutPrefix(r.URL.Path, "/v1/terminal-sessions/")
	return ok && r.Method == http.MethodPost && (strings.HasSuffix(rest, "/code-join") || strings.HasSuffix(rest, "/guest-browser-ticket"))
}

// providerSignOut is where sign-in providers send logout tokens (ProviderSignOut). A provider sends many at once, so only the
// refused ones count.
func providerSignOut(r *http.Request) bool {
	return r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/auth/") && strings.HasSuffix(r.URL.Path, "/sign-out")
}

// signInLimit limits sign-in requests per client network in memory, before any database work,
// and failed secret exchanges the same way.
func signInLimit(limiter *ratelimit.Limiter, next http.Handler) http.Handler {
	return signInLimitWith(limiter, newRenewalRefusals(nil, nil), next)
}

func signInLimitWith(limiter *ratelimit.Limiter, renewals *renewalRefusals, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodPost && r.URL.Path == "/v1/helper-identity-renewals" && renewals.serve(w, r, next) {
			return
		}
		if r.Method == http.MethodPost && strings.HasPrefix(r.URL.Path, "/v1/recording-shares/") {
			// Anybody may open a shared recording, and each open reaches its owner's machine.
			if ok, wait := limiter.Allow("recording-share:" + limitedAddress(r)); !ok {
				writeRateLimited(w, r, wait)
				return
			}
		} else if signInLimited(r) && !providerSignOut(r) {
			if ok, wait := limiter.Allow("sign-in:" + limitedAddress(r)); !ok {
				writeRateLimited(w, r, wait)
				return
			}
		} else if pageLimitedRoutes[r.Method+" "+r.URL.Path] {
			if ok, wait := limiter.Allow("sign-in-page:" + limitedAddress(r)); !ok {
				writeRateLimited(w, r, wait)
				return
			}
		} else if failureLimited(r) || providerSignOut(r) {
			key := "exchange-failure:" + limitedAddress(r)
			if providerSignOut(r) {
				key = "provider-sign-out:" + limitedAddress(r)
			}
			if ok, wait := limiter.Check(key); !ok {
				writeRateLimited(w, r, wait)
				return
			}
			recorder := &statusRecorder{ResponseWriter: w, status: http.StatusOK}
			var code string
			next.ServeHTTP(recorder, r.WithContext(context.WithValue(r.Context(), refusalCodeKey{}, &code)))
			if recorder.status >= 400 && recorder.status < 500 && !secretProvenRefusals[code] {
				limiter.Allow(key)
			}
			return
		}
		next.ServeHTTP(w, r)
	})
}

func writeRateLimited(w http.ResponseWriter, r *http.Request, wait time.Duration) {
	w.Header().Set("Retry-After", strconv.Itoa(max(1, int(math.Ceil(wait.Seconds())))))
	writeError(w, r, http.StatusTooManyRequests, "rate_limited", "Too many attempts from your network. Wait a moment and try again.")
}
