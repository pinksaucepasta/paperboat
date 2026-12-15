package edgehttp

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"github.com/pinksaucepasta/paperboat/shared/errorpage"
	sharedtelemetry "github.com/pinksaucepasta/paperboat/shared/telemetry"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	edgetelemetry "github.com/pinksaucepasta/paperboat/edge/internal/telemetry"
)

const (
	signInMessage = "Sign in to Paperboat in your browser, then open this address again."
	// freeSignInMessage answers a browser page load of a Free plan publication that has no sign-in yet.
	freeSignInMessage = "On the free plan, browser visitors must sign in; APIs and webhooks still pass. Open this address in your browser to sign in. Upgrade to Pro for fully public."
	// freeNotListedMessage answers a signed-in visitor of a Free plan public link who is not its owner or a listed viewer.
	freeNotListedMessage = "On the free plan, browser visitors must be the owner or a viewer the owner added. This account is not one of them. Ask the owner to add you, or use the address from an app or script: APIs and webhooks still pass."
	// noAccessMessage answers a visitor a private address does not admit.
	noAccessMessage = "This account cannot open this address. Sign in with the account it was shared with, or ask its owner to add you."
	retryMessage    = "Wait a moment and try again. If it keeps failing, send the reference below to Paperboat support."
	// forwardUnavailableMessage is what a visitor reads when no node holding the address could be reached.
	edgeStartingMessage       = "Paperboat is starting up. Wait a moment and reload the page."
	forwardUnavailableMessage = "Paperboat could not reach the node serving this address. Wait a moment and reload the page."
	notFoundMessage           = "This address does not exist, or your account cannot open it. Check the link or ask its owner to share it with you."
	badRequestMessage         = "Paperboat could not understand this request. Open the address again from its original link."
)

var defaultErrorMessages = map[int]string{
	http.StatusBadRequest:                  badRequestMessage,
	http.StatusUnauthorized:                signInMessage,
	http.StatusForbidden:                   "Your account cannot open this address. Ask its owner to share it with you.",
	http.StatusNotFound:                    notFoundMessage,
	http.StatusConflict:                    retryMessage,
	http.StatusRequestEntityTooLarge:       "This request is too large. Send less data and try again.",
	http.StatusRequestHeaderFieldsTooLarge: "This request's headers are too large, often from too many cookies. Clear this site's cookies and try again.",
	http.StatusTooManyRequests:             edgeRateLimitedMessage,
	http.StatusBadGateway:                  upstreamUnavailableMessage,
	http.StatusServiceUnavailable:          retryMessage,
	http.StatusGatewayTimeout:              retryMessage,
}

// errorTitles say what happened in plain words; the HTTP reason phrase never reaches a visitor.
const defaultErrorTitle = "Paperboat couldn't finish this request"

var errorTitles = map[int]string{
	http.StatusBadRequest:                  "This link doesn't work",
	http.StatusUnauthorized:                "Sign in to continue",
	http.StatusForbidden:                   "You don't have access to this app",
	http.StatusNotFound:                    "Page not found",
	http.StatusRequestEntityTooLarge:       "Request too large",
	http.StatusRequestHeaderFieldsTooLarge: "Request headers too large",
	http.StatusTooManyRequests:             "Too many requests",
	http.StatusBadGateway:                  "This app isn't responding",
}

// referenceHeader carries the same id the page shows and the edge logs, so support finds the failure from either.
const referenceHeader = errorpage.ReferenceHeader

// readRandom is crypto/rand.Read; a variable so a test can make it fail.
var readRandom = rand.Read

var referenceCounter atomic.Uint64

// newReference is the support reference every Paperboat surface shows: support_ and a version 4 UUID, the format the
// server and the CLI mint (server/internal/supportreport NewReference), so one search finds it anywhere. If the system
// random source fails, the bytes are the clock mixed with a counter, never the same twice.
func newReference() string {
	var b [16]byte
	if _, err := readRandom(b[:]); err != nil {
		for half := 0; half < 2; half++ {
			v := uint64(time.Now().UnixNano()) ^ referenceCounter.Add(1)*0x9e3779b97f4a7c15
			for i := 0; i < 8; i++ {
				b[half*8+i] = byte(v >> (8 * i))
			}
		}
	}
	b[6], b[8] = b[6]&0x0f|0x40, b[8]&0x3f|0x80
	h := hex.EncodeToString(b[:])
	return "support_" + h[:8] + "-" + h[8:12] + "-" + h[12:16] + "-" + h[16:20] + "-" + h[20:]
}

// sampledLog lets through at most limit lines per second and tells the first line of the next second how many it
// dropped in between.
type sampledLog struct {
	mu         sync.Mutex
	window     time.Time
	logged     int
	suppressed int
	limit      int
}

// fourxxLogPerSecond is the most edge_http_4xx lines logged per second.
const fourxxLogPerSecond = 20

var fourxxSample = &sampledLog{limit: fourxxLogPerSecond}

// allow reports whether this line may be logged and, if so, how many were dropped since the last one that was.
func (s *sampledLog) allow(now time.Time) (ok bool, suppressed int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if now.Sub(s.window) >= time.Second {
		s.window, s.logged = now, 0
	}
	if s.logged >= s.limit {
		s.suppressed++
		return false, 0
	}
	s.logged++
	suppressed, s.suppressed = s.suppressed, 0
	return true, suppressed
}

// writeErrorPage answers with the branded page. An empty message uses the status's default sentence.
func writeErrorPage(w http.ResponseWriter, status int, message string) {
	writeErrorPageLink(w, status, message, "", "")
}

// writeErrorPageLink makes one link the page's action (an empty linkURL keeps the status's default action: Try again
// for failures a retry can clear, Sign in for 401).
func writeErrorPageLink(w http.ResponseWriter, status int, message, linkText, linkURL string) {
	if message == "" {
		message = defaultErrorMessages[status]
	}
	if message == "" {
		message = retryMessage
	}
	title := errorTitles[status]
	if title == "" {
		title = defaultErrorTitle
	}
	if linkURL == "" {
		switch status {
		case http.StatusUnauthorized:
			linkText, linkURL = "Sign in", "/"
		case http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout, http.StatusConflict, http.StatusTooManyRequests:
			linkText = "Try again" // an empty href reloads the address
		}
	}
	ref := noteErrorPageRef(status, writerSupportReference(w))
	writeErrorPageBody(w, status, title, message, linkText, linkURL, ref, 0)
}

// noteErrorPageRef logs the page with the request's own reference (minted when the request arrived and sent to the
// device), or a fresh one when the request has none.
func noteErrorPageRef(status int, ref string) string {
	if ref == "" {
		ref = newReference()
	}
	if status == http.StatusNotFound {
		// Which check answered "not found": the visitor's own page shows the same reference.
		logUnserved("page_404", "", "reference", ref, "at", callSites())
	}
	switch {
	case status >= http.StatusInternalServerError:
		// Every 5xx the edge itself answers is a user-visible failure; the deploy gate counts these.
		edgetelemetry.Log(context.Background(), sharedtelemetry.SeverityWarn, "edge_http_5xx", sharedtelemetry.OutcomeFailed, "status", status, "reference", ref)
		edgetelemetry.NoteErrorPage(ref, status)
	case status >= http.StatusBadRequest:
		// A 4xx flood (a scanner, a dead link in a page) must not become a log flood: sampled, 5xx never are. The same
		// sample decides which 4xx references go to the server's support_reports.
		if ok, suppressed := fourxxSample.allow(time.Now()); ok {
			edgetelemetry.Log(context.Background(), sharedtelemetry.SeverityInfo, "edge_http_4xx", sharedtelemetry.OutcomeRejected, "status", status, "reference", ref, "suppressed", suppressed)
			edgetelemetry.NoteErrorPage(ref, status)
		}
	}
	return ref
}

// writeErrorPageBody writes the branded page (shared/errorpage); refresh, when positive, reloads it after that many seconds.
func writeErrorPageBody(w http.ResponseWriter, status int, title, message, linkText, linkURL, ref string, refresh int) {
	errorpage.Write(w, errorpage.Page{Status: status, Title: title, Message: message, ActionText: linkText, ActionURL: linkURL, Reference: ref, Refresh: refresh})
}

// writeRefusal answers a limit or block the edge applied itself (edge abuse plan 3.8). The typed
// X-Paperboat-Error code tells owners and scripts which one; the visitor sees only plain words. A
// browser navigation (Accept names text/html) gets the branded page, reloading itself after
// Retry-After; anything else gets application/problem+json (RFC 9457). Retry-After is set whenever
// waiting helps. A WebSocket upgrade gets the same status before any 101, which the page that opened
// it cannot read; that page shows its own error.
func writeRefusal(w http.ResponseWriter, r *http.Request, status int, code, title, message string, retryAfter time.Duration) {
	writeRefusalLink(w, r, status, code, title, message, retryAfter, "", "")
}

// writeRefusalLink is writeRefusal with one link as the page's action (and named in the problem document's detail).
func writeRefusalLink(w http.ResponseWriter, r *http.Request, status int, code, title, message string, retryAfter time.Duration, linkText, linkURL string) {
	seconds := 0
	if retryAfter > 0 {
		seconds = int((retryAfter + time.Second - 1) / time.Second)
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
	}
	w.Header().Set("X-Paperboat-Error", code)
	ref := noteErrorPageRef(status, writerSupportReference(w))
	if r != nil && strings.Contains(r.Header.Get("Accept"), "text/html") {
		if linkURL == "" && seconds > 0 {
			linkText = "Try again"
		}
		writeErrorPageBody(w, status, title, message, linkText, linkURL, ref, seconds)
		return
	}
	if linkURL != "" {
		message += " " + linkURL
	}
	h := w.Header()
	h.Set("Content-Type", "application/problem+json")
	h.Set("Cache-Control", "no-store")
	h.Set("X-Content-Type-Options", "nosniff")
	h.Set(referenceHeader, ref)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(problem{Type: "urn:paperboat:error:" + code, Title: title, Status: status, Detail: message, Code: code, RetryAfter: seconds, Reference: ref})
}

// problem is an RFC 9457 problem document; code, retry_after and reference are extension members.
type problem struct {
	Type       string `json:"type"`
	Title      string `json:"title"`
	Status     int    `json:"status"`
	Detail     string `json:"detail"`
	Code       string `json:"code"`
	RetryAfter int    `json:"retry_after,omitempty"`
	Reference  string `json:"reference"`
}
