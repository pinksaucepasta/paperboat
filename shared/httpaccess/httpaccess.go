// Package httpaccess gives the HTTP requests a Paperboat process serves a structured end line, and reports
// each 5xx nothing else reported exactly once. It logs every 3xx, 4xx, 5xx and aborted request, and of the
// successes the slow ones and one in SampleEvery. Each class has its own per-second bound, so the log does
// not grow with traffic, and the next admitted line says how many were left out. A line never carries the
// path, query, headers or body: only the matched ServeMux pattern and, for visitor-facing names, a short
// digest of the host.
package httpaccess

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"io"
	"log"
	"log/slog"
	"net"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

const (
	// ErrorCodeHeader is the response header that names why Paperboat refused or failed a request.
	ErrorCodeHeader = "X-Paperboat-Error"
	// PageReferenceHeader carries the support reference an edge error page shows.
	PageReferenceHeader = "X-Paperboat-Reference"
	// Message is the message of the end line.
	Message = "http_end"

	// statusClientClosedRequest is the conventional log status of a request whose client left before any answer.
	statusClientClosedRequest = 499

	// SlowRequest is the duration from which a successful request is always worth a line.
	SlowRequest = time.Second
	// SampleEvery is how many successful requests share one sampled line.
	SampleEvery = 100
)

type lineClass int

const (
	classSuccess  lineClass = iota // 2xx and 101: slow or sampled
	classOther                     // 3xx and aborted answers
	classRejected                  // 4xx
	classUpstream                  // a 5xx that is the proxied application's own answer
	classFailed                    // every other 5xx
	classDaemon                    // the budget of every FailuresOnly wrapper
	classes
)

// linesPerSecond bounds each class's lines for the whole process.
var linesPerSecond = [classes]int{classSuccess: 5, classOther: 5, classRejected: 20, classUpstream: 5, classFailed: 20, classDaemon: 1}

// limiter is the process's line budget. Every wrapper shares one, including a wrapper made per connection or stream.
type limiter struct {
	successes  atomic.Uint64
	mu         sync.Mutex
	second     [classes]int64
	lines      [classes]int
	suppressed [classes]int
}

var processLimiter limiter

func (l *limiter) admit(class lineClass, now time.Time) (ok bool, suppressed int) {
	second := now.Unix()
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.second[class] != second {
		l.second[class], l.lines[class] = second, 0
	}
	if l.lines[class] >= linesPerSecond[class] {
		l.suppressed[class]++
		return false, 0
	}
	l.lines[class]++
	suppressed, l.suppressed[class] = l.suppressed[class], 0
	return true, suppressed
}

// Marks is what the code serving one request tells the wrapper about its answer. It is safe for concurrent use.
type Marks struct {
	reported atomic.Bool
	upstream atomic.Bool
	code     atomic.Pointer[string]
}

type marksKey struct{}

// WithMarks binds marks to ctx, for a service that runs its own wrapper.
func WithMarks(ctx context.Context, marks *Marks) context.Context {
	return context.WithValue(ctx, marksKey{}, marks)
}

func marksFrom(ctx context.Context) *Marks {
	if ctx == nil {
		return nil
	}
	marks, _ := ctx.Value(marksKey{}).(*Marks)
	return marks
}

// MarkReported says that the request ctx belongs to needs no further 5xx report: its failure was reported, or its 5xx
// is an expected answer (not ready, draining, load shed). The failure reporters call it themselves.
func MarkReported(ctx context.Context) {
	if marks := marksFrom(ctx); marks != nil {
		marks.reported.Store(true)
	}
}

// MarkUpstream says that the answer of ctx's request is the proxied application's own, not a Paperboat failure.
func MarkUpstream(ctx context.Context) {
	if marks := marksFrom(ctx); marks != nil {
		marks.upstream.Store(true)
	}
}

// NoteCode records the error code of ctx's answer, for services whose error answers carry it only in the body.
func NoteCode(ctx context.Context, code string) {
	if marks := marksFrom(ctx); marks != nil && code != "" {
		marks.code.Store(&code)
	}
}

// Reported reports whether MarkReported was called.
func (m *Marks) Reported() bool { return m != nil && m.reported.Load() }

// Code is the code NoteCode recorded, or "".
func (m *Marks) Code() string {
	if m == nil {
		return ""
	}
	if code := m.code.Load(); code != nil {
		return *code
	}
	return ""
}

// Failure is a 5xx answer that nothing else reported. It is the error handed to a reporter and carries only fixed
// labels.
type Failure struct {
	Server           string
	Status           int
	Code             string
	SupportReference string
	// ErrorPage says the answer carried PageReferenceHeader.
	ErrorPage bool
}

func (f Failure) Error() string { return "HTTP request answered a server error" }

// DiagnosticStatus lets the failure projection keep the status.
func (f Failure) DiagnosticStatus() int { return f.Status }

// Options configures a wrapper.
type Options struct {
	// Server names which of the process's HTTP servers this is: a fixed label.
	Server string
	// Logger receives the end lines; nil is slog.Default() at the time of each line.
	Logger *slog.Logger
	// Report, when set, is called once for a 5xx nothing else reported, under the same bound as the 5xx lines.
	Report func(context.Context, Failure)
	// HashHost adds a short digest of the request's host name, for servers whose names are visitors'.
	HashHost bool
	// FailuresOnly keeps only the 5xx lines, one a second for all such wrappers together: for a device's local servers,
	// whose lines share a small bounded diagnostics record.
	FailuresOnly bool

	limiter *limiter
}

type handler struct {
	options Options
	next    http.Handler
}

// Wrap is next with end lines and 5xx reports.
func Wrap(options Options, next http.Handler) http.Handler {
	if options.limiter == nil {
		options.limiter = &processLimiter
	}
	return &handler{options: options, next: next}
}

func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	started := time.Now()
	rec, writer := wrapWriter(w)
	if h.options.Report != nil {
		r = r.WithContext(WithMarks(r.Context(), &rec.marks))
	}
	// Deferred, and without recover: a panic keeps its stack and reaches whoever handles it.
	defer h.finish(rec, r, started)
	h.next.ServeHTTP(writer, r)
	rec.completed = true
}

func (h *handler) finish(rec *recorder, r *http.Request, started time.Time) {
	duration := time.Since(started)
	status := rec.status
	if status == 0 {
		switch {
		case rec.hijacked:
			status = http.StatusSwitchingProtocols
		case rec.completed && r.Context().Err() == context.Canceled:
			// Nothing was written to a client that had left (a proxy gives up silently): not a success.
			status = statusClientClosedRequest
		case rec.completed:
			status = http.StatusOK
		default:
			status = http.StatusInternalServerError
		}
	}
	aborted := !rec.completed
	class := classSuccess
	switch {
	case status >= 500:
		class = classFailed
		if rec.marks.upstream.Load() {
			class = classUpstream
		}
	case aborted:
		class = classOther
	case status >= 400:
		class = classRejected
	case status >= 300:
		class = classOther
	}
	if h.options.FailuresOnly {
		if status < 500 {
			return
		}
	} else if class == classSuccess && duration < SlowRequest && h.options.limiter.successes.Add(1)%SampleEvery != 1 {
		return
	}
	h.line(rec, r, class, status, aborted, duration, started.Add(duration))
}

func (h *handler) line(rec *recorder, r *http.Request, class lineClass, status int, aborted bool, duration time.Duration, now time.Time) {
	budget := class
	if h.options.FailuresOnly {
		budget = classDaemon
	}
	ok, suppressed := h.options.limiter.admit(budget, now)
	if !ok {
		return
	}
	header := rec.dst.Header()
	upstream := rec.marks.upstream.Load()
	code := rec.marks.Code()
	// A proxied application's headers do not name a Paperboat error.
	if code == "" && status >= 300 && !upstream {
		code = header.Get(ErrorCodeHeader)
	}
	pageReference := header.Get(PageReferenceHeader)
	reference := pageReference
	if !supportref.Valid(reference) {
		reference = header.Get(supportref.Header)
	}
	if !supportref.Valid(reference) {
		reference = ""
	}
	// A client that left met no server failure: the answer went nowhere.
	gone := (status >= 500 || aborted) && r.Context().Err() == context.Canceled
	report := class == classFailed && !gone && h.options.Report != nil && !rec.marks.reported.Load()
	if report && reference == "" {
		reference = supportref.New()
	}
	attrs := make([]slog.Attr, 0, 12)
	attrs = append(attrs, slog.String("server", h.options.Server), slog.String("method", method(r.Method)), slog.Int("status", status))
	if r.Pattern != "" {
		attrs = append(attrs, slog.String("route", r.Pattern))
	}
	if token(code, 64) {
		attrs = append(attrs, slog.String("code", code))
	} else {
		code = ""
	}
	attrs = append(attrs, slog.Int64("duration_ms", duration.Milliseconds()))
	if reference != "" {
		attrs = append(attrs, slog.String("support_reference", reference))
	}
	if correlation := header.Get("Correlation-Id"); correlation != reference && token(correlation, 200) {
		attrs = append(attrs, slog.String("correlation_id", correlation))
	}
	if h.options.HashHost && r.Host != "" {
		attrs = append(attrs, slog.String("name", HostDigest(r.Host)))
	}
	if upstream {
		attrs = append(attrs, slog.Bool("upstream", true))
	}
	if aborted {
		attrs = append(attrs, slog.Bool("aborted", true))
	}
	if gone {
		attrs = append(attrs, slog.Bool("client_gone", true))
	}
	if suppressed > 0 {
		attrs = append(attrs, slog.Int("suppressed", suppressed))
	}
	level := slog.LevelInfo
	if class == classFailed && !gone {
		level = slog.LevelWarn
	}
	logger := h.options.Logger
	if logger == nil {
		logger = slog.Default()
	}
	logger.LogAttrs(context.WithoutCancel(r.Context()), level, Message, attrs...)
	if report {
		h.options.Report(r.Context(), Failure{Server: h.options.Server, Status: status, Code: code, SupportReference: reference, ErrorPage: pageReference != ""})
	}
}

// HostDigest is the short digest a name is logged as, enough to match a probe's own names. A port is not part of it.
func HostDigest(host string) string {
	if name, _, err := net.SplitHostPort(host); err == nil {
		host = name
	}
	digest := sha256.Sum256([]byte(strings.TrimSuffix(strings.ToLower(host), ".")))
	return hex.EncodeToString(digest[:6])
}

// method keeps a client-chosen method from putting arbitrary text in the log.
func method(value string) string {
	switch value {
	case http.MethodGet, http.MethodHead, http.MethodPost, http.MethodPut, http.MethodPatch, http.MethodDelete, http.MethodConnect, http.MethodOptions, http.MethodTrace:
		return value
	}
	return "other"
}

// token reports whether value is a bounded identifier. Response headers can come from a proxied application.
func token(value string, limit int) bool {
	if value == "" || len(value) > limit {
		return false
	}
	for i := 0; i < len(value); i++ {
		c := value[i]
		if !(c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z' || c >= '0' && c <= '9' || c == '_' || c == '-' || c == '.' || c == ':') {
			return false
		}
	}
	return true
}

// recorder keeps what the end line needs. The types below add the optional interfaces of the writer it wraps, so a
// handler that type-asserts finds exactly what the server offers; Unwrap serves http.ResponseController for the rest.
type recorder struct {
	dst       http.ResponseWriter
	status    int
	hijacked  bool
	completed bool
	marks     Marks
}

func (r *recorder) Header() http.Header         { return r.dst.Header() }
func (r *recorder) Unwrap() http.ResponseWriter { return r.dst }

func (r *recorder) WriteHeader(status int) {
	// An informational status other than the protocol switch is followed by the real one.
	if r.status == 0 && (status >= 200 || status == http.StatusSwitchingProtocols) {
		r.status = status
	}
	r.dst.WriteHeader(status)
}

func (r *recorder) Write(data []byte) (int, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.dst.Write(data)
}

func (r *recorder) flushError() error {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return http.NewResponseController(r.dst).Flush()
}

func (r *recorder) hijack() (net.Conn, *bufio.ReadWriter, error) {
	conn, buffered, err := r.dst.(http.Hijacker).Hijack()
	if err == nil {
		r.hijacked = true
	}
	return conn, buffered, err
}

func (r *recorder) readFrom(source io.Reader) (int64, error) {
	if r.status == 0 {
		r.status = http.StatusOK
	}
	return r.dst.(io.ReaderFrom).ReadFrom(source)
}

type flushWriter struct{ recorder }

func (w *flushWriter) Flush()            { _ = w.flushError() }
func (w *flushWriter) FlushError() error { return w.flushError() }

type hijackWriter struct{ recorder }

func (w *hijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) { return w.hijack() }

type flushHijackWriter struct{ flushWriter }

func (w *flushHijackWriter) Hijack() (net.Conn, *bufio.ReadWriter, error) { return w.hijack() }

// fullWriter is what net/http's HTTP/1 writer offers.
type fullWriter struct{ flushHijackWriter }

func (w *fullWriter) ReadFrom(source io.Reader) (int64, error) { return w.readFrom(source) }

func wrapWriter(w http.ResponseWriter) (*recorder, http.ResponseWriter) {
	_, flushes := w.(http.Flusher)
	_, hijacks := w.(http.Hijacker)
	_, reads := w.(io.ReaderFrom)
	switch {
	case flushes && hijacks && reads:
		out := &fullWriter{}
		out.dst = w
		return &out.recorder, out
	case flushes && hijacks:
		out := &flushHijackWriter{}
		out.dst = w
		return &out.recorder, out
	case flushes:
		out := &flushWriter{}
		out.dst = w
		return &out.recorder, out
	case hijacks:
		out := &hijackWriter{}
		out.dst = w
		return &out.recorder, out
	}
	out := &recorder{dst: w}
	return out, out
}

// ErrorLog is the ErrorLog of a server anybody reaches: the process's own log, panics included, without what net/http
// writes for a handshake somebody on the internet broke off or never meant.
func ErrorLog() *log.Logger {
	return log.New(strangerHandshakes{log.Writer()}, log.Prefix(), log.Flags())
}

type strangerHandshakes struct{ next io.Writer }

func (w strangerHandshakes) Write(line []byte) (int, error) {
	if bytes.Contains(line, []byte("http: TLS handshake error")) {
		return len(line), nil
	}
	return w.next.Write(line)
}
