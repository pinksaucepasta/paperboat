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
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

const (
	signInMessage = "Sign in to Paperboat in your browser, then open this address again."
	// freeSignInMessage answers a browser page load of a Free plan publication that has no sign-in yet.
	// listedSignInMessage answers a page of a public link whose owner chose who can open it in a browser.
	listedSignInMessage = "The owner of this link chose who can open it. Open this address in your browser to sign in."
	freeSignInMessage   = "Only the owner and people they add can open this link. Open this address in your browser to sign in."
	// accessKeyMessage answers a script at a public link that is not open to anyone.
	accessKeyMessage = "This link needs an access key. Create one on the tunnel’s page in the console and send it in the Paperboat-Access-Token header."
	// freeNotListedMessage answers a signed-in visitor of a Free plan public link who is not its owner or a listed viewer.
	freeNotListedMessage = "This account doesn’t have access to this link. Ask its owner to add you."
	// noAccessMessage answers a visitor a private address does not admit.
	noAccessMessage = "This account cannot open this address. Sign in with the account it was shared with, or ask its owner to add you."
	retryMessage    = "Wait a moment and try again. If it keeps failing, send the reference below to the app’s owner."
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
	http.StatusRequestHeaderFieldsTooLarge: "This request’s headers are too large, often from too many cookies. Clear this site’s cookies and try again.",
	http.StatusTooManyRequests:             edgeRateLimitedMessage,
	http.StatusBadGateway:                  upstreamUnavailableMessage,
	http.StatusServiceUnavailable:          retryMessage,
	http.StatusGatewayTimeout:              retryMessage,
}

const defaultErrorTitle = "Paperboat couldn’t finish this request"

// errorTitles say what happened in plain words; the HTTP reason phrase never reaches a visitor.
var errorTitles = map[int]string{
	http.StatusBadRequest:                  "This link doesn’t work",
	http.StatusUnauthorized:                "Sign in to continue",
	http.StatusForbidden:                   "You don’t have access to this app",
	http.StatusNotFound:                    "Page not found",
	http.StatusRequestEntityTooLarge:       "Request too large",
	http.StatusRequestHeaderFieldsTooLarge: "Request headers too large",
	http.StatusTooManyRequests:             "Too many requests",
	http.StatusBadGateway:                  "This app isn’t responding",
	http.StatusServiceUnavailable:          "This app isn’t available right now",
	http.StatusGatewayTimeout:              "This app isn’t available right now",
}

// referenceHeader carries the same id the page shows and the edge logs, so support finds the failure from either.
const referenceHeader = errorpage.ReferenceHeader

// nodeHeader names the edge node that answered, next to the reference: the reference alone does not say
// whose log holds it, and a visitor forwarded to another node is answered by that node.
const nodeHeader = "X-Paperboat-Node"

var nodeIdentity atomic.Pointer[[2]string] // {name, id}, set once at start

// SetNode sets the node name the error pages and their headers show (config.NodeName: its ID, for example
// europe-helsinki-1) and the node id the log lines and the public edgeNodeHeader carry beside it.
func SetNode(name, id string) { nodeIdentity.Store(&[2]string{name, id}) }

func currentNode() string {
	if n := nodeIdentity.Load(); n != nil {
		return n[0]
	}
	return ""
}

func currentNodeID() string {
	if n := nodeIdentity.Load(); n != nil {
		return n[1]
	}
	return ""
}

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

// notFoundPerMinute is the most "not found" pages a minute whose references go to the server; scanners ask for many names.
const notFoundPerMinute = 32

var notFoundNoted hostMinute

// hostMinute lets one page per address and minute through, for at most notFoundPerMinute addresses.
type hostMinute struct {
	mu     sync.Mutex
	minute int64
	hosts  map[string]bool
}

func (m *hostMinute) allow(host string, now time.Time) bool {
	m.mu.Lock()
	defer m.mu.Unlock()
	if minute := now.Unix() / 60; m.hosts == nil || m.minute != minute {
		m.minute, m.hosts = minute, map[string]bool{}
	}
	host = strings.ToLower(host)
	if m.hosts[host] || len(m.hosts) >= notFoundPerMinute {
		return false
	}
	m.hosts[host] = true
	return true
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
	ref := noteErrorPageRef(w, status)
	writeErrorPageBody(w, status, title, message, linkText, linkURL, ref, 0)
}

// noteErrorPageRef logs the page with the request's own reference (minted when the request arrived and sent to the
// device), or a fresh one when the request has none, and sends a 5xx page to the tracker (SetErrorPageReporter).
func noteErrorPageRef(w http.ResponseWriter, status int) string {
	ref := writerSupportReference(w)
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
		edgetelemetry.Log(context.Background(), sharedtelemetry.SeverityWarn, "edge_http_5xx", sharedtelemetry.OutcomeFailed, "status", status, "reference", ref, "node", currentNode(), "node_id", currentNodeID())
		edgetelemetry.NoteErrorPage(ref, status)
		if report := errorPageReport.Load(); report != nil && !pageReported(w) {
			// Synchronous, so the event's stack names the path that chose the page.
			sites := callSites()
			(*report)(reporting.WithSupportReference(context.Background(), ref), sites, ErrorPageFailure{Status: status, Site: sites})
		}
	case status >= http.StatusBadRequest:
		// A 4xx flood (a scanner, a dead link in a page) must not become a log flood: sampled, 5xx never are. The same
		// sample decides which 4xx references go to the server's support_reports; of "not found", one per address and minute.
		if ok, suppressed := fourxxSample.allow(time.Now()); ok {
			edgetelemetry.Log(context.Background(), sharedtelemetry.SeverityInfo, "edge_http_4xx", sharedtelemetry.OutcomeRejected, "status", status, "reference", ref, "node", currentNode(), "node_id", currentNodeID(), "suppressed", suppressed)
			if status != http.StatusNotFound || notFoundNoted.allow(writerHost(w), time.Now()) {
				edgetelemetry.NoteErrorPage(ref, status)
			}
		}
	}
	return ref
}

// writeErrorPageBody writes the branded page (shared/errorpage); refresh, when positive, reloads it after that many seconds.
func writeErrorPageBody(w http.ResponseWriter, status int, title, message, linkText, linkURL, ref string, refresh int) {
	setNodeHeader(w.Header())
	errorpage.Write(w, errorpage.Page{Status: status, Title: title, Message: message, ActionText: linkText, ActionURL: linkURL, Reference: ref, Node: currentNode(), Refresh: refresh})
}

func setNodeHeader(h http.Header) {
	if node := currentNode(); node != "" {
		h.Set(nodeHeader, node)
	}
}

// writeRefusal answers a limit or block the edge applied itself. X-Paperboat-Error carries the code for
// owners and scripts. A browser navigation gets the branded page, reloading after Retry-After; anything
// else gets application/problem+json (RFC 9457). A WebSocket upgrade gets the same status before any 101.
func writeRefusal(w http.ResponseWriter, r *http.Request, status int, code, title, message string, retryAfter time.Duration) {
	writeRefusalLink(w, r, status, code, title, message, retryAfter, "", "")
}

// writeRefusalLink is writeRefusal with one link as the page's action (and named in the problem document's detail).
func writeRefusalLink(w http.ResponseWriter, r *http.Request, status int, code, title, message string, retryAfter time.Duration, linkText, linkURL string) {
	seconds := 0
	if retryAfter > 0 {
		seconds = int((retryAfter + time.Second - 1) / time.Second)
	}
	writeRefusalBody(w, r, status, code, title, message, seconds, linkText, linkURL, noteErrorPageRef(w, status))
}

// writeRefusalBody writes a refusal under the reference ref; seconds is its Retry-After, 0 for none.
func writeRefusalBody(w http.ResponseWriter, r *http.Request, status int, code, title, message string, seconds int, linkText, linkURL, ref string) {
	if seconds > 0 {
		w.Header().Set("Retry-After", strconv.Itoa(seconds))
	}
	w.Header().Set("X-Paperboat-Error", code)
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
	setNodeHeader(h)
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(problem{Type: "urn:paperboat:error:" + code, Title: title, Status: status, Detail: message, Code: code, RetryAfter: seconds, Reference: ref, Node: currentNode()})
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
	Node       string `json:"node,omitempty"`
}

// answerInternalFailure answers a failure of the edge itself (its configuration or its own state, never the
// visitor's request): 503 with the reference, reported once per streak of stage (reporting.InternalFailure) through
// report, never the 404 of a name that does not exist. A visitor who already left is not reported.
func answerInternalFailure(w http.ResponseWriter, r *http.Request, report func(context.Context, error), stage, message string, err error) {
	if report != nil && r.Context().Err() == nil {
		report(r.Context(), reporting.InternalFailure{Stage: stage, Err: err})
	}
	if report != nil {
		w = reportedPage{w} // reported above, or the visitor left: the page is not reported again
	}
	writeErrorPage(w, http.StatusServiceUnavailable, message)
}

// errorPageReport receives every branded 5xx page the edge answers (SetErrorPageReporter).
var errorPageReport atomic.Pointer[func(ctx context.Context, site string, err error)]

// SetErrorPageReporter sets where every branded 5xx page goes: ctx carries the page's support reference, site is
// the file:line chain that chose the page (one streak per site), err is an ErrorPageFailure.
func SetErrorPageReporter(report func(ctx context.Context, site string, err error)) {
	errorPageReport.Store(&report)
}

// ErrorPageFailure is a branded 5xx page the edge answered a visitor: Site is the file:line chain that chose it.
type ErrorPageFailure struct {
	Status int
	Site   string
}

func (f ErrorPageFailure) Error() string {
	return "edge answered a " + strconv.Itoa(f.Status) + " error page at " + f.Site
}

// DiagnosticStatus is the page's status, the fault's http_status.
func (f ErrorPageFailure) DiagnosticStatus() int { return f.Status }

// reportedPage marks a writer whose failure its writer already reported (answerInternalFailure).
type reportedPage struct{ http.ResponseWriter }

func (w reportedPage) Unwrap() http.ResponseWriter { return w.ResponseWriter }

func pageReported(w http.ResponseWriter) bool {
	for depth := 0; w != nil && depth < 16; depth++ {
		if _, ok := w.(reportedPage); ok {
			return true
		}
		unwrapper, ok := w.(interface{ Unwrap() http.ResponseWriter })
		if !ok {
			return false
		}
		w = unwrapper.Unwrap()
	}
	return false
}

// writeRequestTooLarge refuses a request body over limit bytes, the server's limit for Paperboat's own edges.
func writeRequestTooLarge(w http.ResponseWriter, r *http.Request, limit int64) {
	size := strconv.FormatFloat(float64(limit)/1e9, 'f', -1, 64) + " GB"
	writeRefusal(w, r, http.StatusRequestEntityTooLarge, "request_body_too_large", errorTitles[http.StatusRequestEntityTooLarge],
		"One upload through Paperboat’s edges can be at most "+size+". Send it in smaller parts, or use your own edge, which has no limit.", 0)
}
