package httpaccess

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

type lines struct {
	mu  sync.Mutex
	out bytes.Buffer
}

func (l *lines) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.out.Write(p)
}

func (l *lines) all(t *testing.T) []map[string]any {
	t.Helper()
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []map[string]any
	for _, line := range strings.Split(strings.TrimSpace(l.out.String()), "\n") {
		if line == "" {
			continue
		}
		var value map[string]any
		if err := json.Unmarshal([]byte(line), &value); err != nil {
			t.Fatal(err)
		}
		out = append(out, value)
	}
	return out
}

func testOptions(log *lines, reports *[]Failure) Options {
	options := Options{Server: "test", Logger: slog.New(slog.NewJSONHandler(log, nil)), limiter: &limiter{}}
	if reports != nil {
		options.Report = func(_ context.Context, failure Failure) { *reports = append(*reports, failure) }
	}
	return options
}

func serve(h http.Handler, r *http.Request) {
	h.ServeHTTP(httptest.NewRecorder(), r)
}

func TestEndLineCarriesStatusCodeAndReference(t *testing.T) {
	const reference = "support_0f9f6a1c-1111-4222-8333-444455556666"
	for _, test := range []struct {
		status   int
		code     string
		level    string
		reported bool
	}{
		{http.StatusNotFound, "not_found", "INFO", false},
		{http.StatusBadGateway, "upstream_unavailable", "WARN", true},
		{http.StatusInternalServerError, "internal_error", "WARN", true},
		{http.StatusFound, "", "INFO", false},
	} {
		var log lines
		var reports []Failure
		h := Wrap(testOptions(&log, &reports), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
			if test.code != "" {
				w.Header().Set(ErrorCodeHeader, test.code)
			}
			w.Header().Set(PageReferenceHeader, reference)
			w.WriteHeader(test.status)
		}))
		serve(h, httptest.NewRequest(http.MethodPost, "/v1/secret-id/token?key=hidden", nil))
		got := log.all(t)
		if len(got) != 1 {
			t.Fatalf("status %d: %d lines", test.status, len(got))
		}
		line := got[0]
		code, _ := line["code"].(string)
		if line["msg"] != Message || line["status"] != float64(test.status) || code != test.code || line["support_reference"] != reference || line["level"] != test.level || line["server"] != "test" || line["method"] != "POST" {
			t.Fatalf("status %d: line %v", test.status, line)
		}
		if _, ok := line["duration_ms"]; !ok {
			t.Fatalf("status %d: no duration in %v", test.status, line)
		}
		if raw, _ := json.Marshal(line); strings.Contains(string(raw), "secret-id") || strings.Contains(string(raw), "hidden") {
			t.Fatalf("path or query in the line: %s", raw)
		}
		if test.reported != (len(reports) == 1) || len(reports) > 1 {
			t.Fatalf("status %d: reports %v", test.status, reports)
		}
		if test.reported && (reports[0].Status != test.status || reports[0].Code != test.code || reports[0].SupportReference != reference || !reports[0].ErrorPage) {
			t.Fatalf("status %d: report %+v", test.status, reports[0])
		}
	}
}

func TestUnreferenced5xxSharesAMintedReference(t *testing.T) {
	var log lines
	var reports []Failure
	serve(Wrap(testOptions(&log, &reports), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(503) })), httptest.NewRequest(http.MethodGet, "/", nil))
	line := log.all(t)[0]
	reference, _ := line["support_reference"].(string)
	if !supportref.Valid(reference) || len(reports) != 1 || reports[0].SupportReference != reference || reports[0].ErrorPage {
		t.Fatalf("line %v, reports %v", line, reports)
	}
}

func TestAlreadyReportedUpstreamAndGoneAreNotReported(t *testing.T) {
	for name, test := range map[string]struct {
		mark   func(context.Context)
		cancel bool
		field  string
	}{
		"reported":    {mark: MarkReported},
		"upstream":    {mark: MarkUpstream, field: "upstream"},
		"client gone": {mark: func(context.Context) {}, cancel: true, field: "client_gone"},
	} {
		var log lines
		var reports []Failure
		ctx, cancel := context.WithCancel(context.Background())
		h := Wrap(testOptions(&log, &reports), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// A reporter is often handed a derived context.
			derived, done := context.WithTimeout(context.WithoutCancel(r.Context()), time.Second)
			defer done()
			test.mark(derived)
			if test.cancel {
				cancel()
			}
			w.WriteHeader(http.StatusBadGateway)
		}))
		serve(h, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx))
		cancel()
		got := log.all(t)
		if len(got) != 1 || len(reports) != 0 || test.field != "" && got[0][test.field] != true {
			t.Fatalf("%s: lines %v, reports %v", name, got, reports)
		}
	}
}

func TestAClientThatLeftBeforeAnyAnswerIsNotASuccess(t *testing.T) {
	var log lines
	var reports []Failure
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	h := Wrap(testOptions(&log, &reports), http.HandlerFunc(func(http.ResponseWriter, *http.Request) { cancel() }))
	serve(h, httptest.NewRequest(http.MethodGet, "/", nil).WithContext(ctx))
	if got := log.all(t); len(got) != 1 || got[0]["status"] != float64(499) || len(reports) != 0 {
		t.Fatalf("lines %v, reports %v", got, reports)
	}
}

func TestVisitorNamesAreLoggedAsADigest(t *testing.T) {
	var log lines
	options := testOptions(&log, nil)
	options.HashHost = true
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	request.Host = "My-Secret-App.preview.example.test:443"
	serve(Wrap(options, http.NotFoundHandler()), request)
	raw := log.out.String()
	if strings.Contains(strings.ToLower(raw), "secret-app") {
		t.Fatalf("the name is in the line: %s", raw)
	}
	if got := log.all(t)[0]["name"]; got != HostDigest("my-secret-app.preview.example.test") || len(got.(string)) != 12 {
		t.Fatalf("name %v", got)
	}
}

func TestSuccessesAreSampledAndEveryClassIsBounded(t *testing.T) {
	var log lines
	var reports []Failure
	options := testOptions(&log, &reports)
	status := http.StatusOK
	h := Wrap(options, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	for range 3 * SampleEvery {
		serve(h, request)
	}
	if got := len(log.all(t)); got != 3 {
		t.Fatalf("%d lines for %d fast successes, want 3", got, 3*SampleEvery)
	}
	for _, class := range []struct {
		status int
		class  lineClass
	}{{http.StatusNotFound, classRejected}, {http.StatusServiceUnavailable, classFailed}, {http.StatusMovedPermanently, classOther}} {
		log.out.Reset()
		reports = nil
		status = class.status
		options.limiter.second[class.class] = 0
		for range 10_000 {
			serve(h, request)
		}
		got := log.all(t)
		// The loop may cross second boundaries; each second admits at most the bound.
		if len(got) == 0 || len(got) > 5*linesPerSecond[class.class] {
			t.Fatalf("status %d: %d lines", class.status, len(got))
		}
		if class.class == classFailed && len(reports) != len(got) {
			t.Fatalf("%d reports for %d lines", len(reports), len(got))
		}
	}
}

func TestTheBoundCountsWhatItLeftOut(t *testing.T) {
	l := &limiter{}
	now := time.Unix(1000, 0)
	admitted := 0
	for range 100 {
		if ok, _ := l.admit(classRejected, now); ok {
			admitted++
		}
	}
	if admitted != linesPerSecond[classRejected] {
		t.Fatalf("admitted %d", admitted)
	}
	if ok, _ := l.admit(classFailed, now); !ok {
		t.Fatal("a 4xx flood hid a 5xx")
	}
	if ok, suppressed := l.admit(classRejected, now.Add(time.Second)); !ok || suppressed != 100-admitted {
		t.Fatalf("next second: %v, suppressed %d", ok, suppressed)
	}
}

func TestSlowSuccessIsAlwaysLogged(t *testing.T) {
	var log lines
	options := testOptions(&log, nil)
	options.limiter.successes.Store(1) // not the sampled one
	h := &handler{options: options}
	rec, _ := wrapWriter(httptest.NewRecorder())
	rec.completed = true
	h.finish(rec, httptest.NewRequest(http.MethodGet, "/", nil), time.Now().Add(-2*SlowRequest))
	if got := log.all(t); len(got) != 1 || got[0]["status"] != float64(200) {
		t.Fatalf("lines %v", got)
	}
}

func TestFailuresOnlyKeepsOnly5xxAtOneASecond(t *testing.T) {
	var log lines
	options := testOptions(&log, nil)
	options.FailuresOnly = true
	status := 200
	h := Wrap(options, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(status) }))
	request := httptest.NewRequest(http.MethodGet, "/", nil)
	for _, quiet := range []int{200, 302, 404} {
		status = quiet
		for range 2 * SampleEvery {
			serve(h, request)
		}
	}
	if got := log.all(t); len(got) != 0 {
		t.Fatalf("lines %v", got)
	}
	status = 500
	started := time.Now()
	for range 1000 {
		serve(h, request)
	}
	if got := len(log.all(t)); got < 1 || got > 2+int(time.Since(started)/time.Second) {
		t.Fatalf("%d lines", got)
	}
}

func TestPanicIsLoggedAndPropagates(t *testing.T) {
	var log lines
	var reports []Failure
	h := Wrap(testOptions(&log, &reports), http.HandlerFunc(func(http.ResponseWriter, *http.Request) { panic(http.ErrAbortHandler) }))
	func() {
		defer func() {
			if recover() != http.ErrAbortHandler {
				t.Fatal("the panic did not reach the caller")
			}
		}()
		serve(h, httptest.NewRequest(http.MethodGet, "/", nil))
	}()
	got := log.all(t)
	if len(got) != 1 || got[0]["aborted"] != true || got[0]["status"] != float64(500) || len(reports) != 1 {
		t.Fatalf("lines %v, reports %v", got, reports)
	}
}

func TestArbitraryResponseHeadersAndMethodsStayOutOfTheLine(t *testing.T) {
	var log lines
	h := Wrap(testOptions(&log, nil), http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set(ErrorCodeHeader, "user@example.test said no")
		w.Header().Set(supportref.Header, "not a reference")
		w.Header().Set("Correlation-Id", strings.Repeat("a", 201))
		w.WriteHeader(500)
	}))
	serve(h, httptest.NewRequest("WEIRDMETHOD", "/", nil))
	line := log.all(t)[0]
	for _, field := range []string{"code", "support_reference", "correlation_id"} {
		if _, ok := line[field]; ok {
			t.Fatalf("%s in %v", field, line)
		}
	}
	if line["method"] != "other" {
		t.Fatalf("method %v", line["method"])
	}
}

func TestMuxPatternIsTheRoute(t *testing.T) {
	var log lines
	var reports []Failure
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/things/{id}", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(404) })
	for _, r := range []*[]Failure{nil, &reports} {
		log.out.Reset()
		serve(Wrap(testOptions(&log, r), mux), httptest.NewRequest(http.MethodGet, "/v1/things/abc123", nil))
		if got := log.all(t)[0]["route"]; got != "GET /v1/things/{id}" {
			t.Fatalf("route %v", got)
		}
	}
}

// The writer a handler sees keeps the interfaces of the server's: upgrades, streaming and sendfile depend on them.
func TestServerWriterInterfacesSurvive(t *testing.T) {
	var log lines
	h := Wrap(testOptions(&log, nil), http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, flushes := w.(http.Flusher)
		_, hijacks := w.(http.Hijacker)
		_, reads := w.(io.ReaderFrom)
		if !flushes || !hijacks || !reads {
			t.Errorf("flusher %v hijacker %v readerfrom %v", flushes, hijacks, reads)
		}
		if err := http.NewResponseController(w).SetWriteDeadline(time.Now().Add(time.Minute)); err != nil {
			t.Error(err)
		}
		if r.URL.Path == "/upgrade" {
			conn, buffered, err := w.(http.Hijacker).Hijack()
			if err != nil {
				t.Error(err)
				return
			}
			defer conn.Close()
			_, _ = buffered.WriteString("HTTP/1.1 101 Switching Protocols\r\n\r\n")
			_ = buffered.Flush()
			return
		}
		_, _ = io.Copy(w, strings.NewReader("body"))
		if err := http.NewResponseController(w).Flush(); err != nil {
			t.Error(err)
		}
	}))
	server := httptest.NewServer(h)
	defer server.Close()
	for path, want := range map[string]int{"/": 200, "/upgrade": 101} {
		response, err := http.Get(server.URL + path)
		if err != nil {
			t.Fatal(err)
		}
		_ = response.Body.Close()
		if response.StatusCode != want {
			t.Fatalf("%s: %d", path, response.StatusCode)
		}
	}
	plain, writer := wrapWriter(struct{ http.ResponseWriter }{httptest.NewRecorder()})
	if _, ok := writer.(http.Flusher); ok || plain.dst == nil {
		t.Fatal("a writer without Flush gained it")
	}
}

type discardWriter struct{ header http.Header }

func (w discardWriter) Header() http.Header       { return w.header }
func (discardWriter) Write(p []byte) (int, error) { return len(p), nil }
func (discardWriter) WriteHeader(int)             {}
func (discardWriter) Flush()                      {}

func benchmarkSuccess(b *testing.B, report func(context.Context, Failure), wrapped bool) {
	var h http.Handler = http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) })
	if wrapped {
		h = Wrap(Options{Server: "bench", Logger: slog.New(slog.NewJSONHandler(io.Discard, nil)), Report: report, limiter: &limiter{}}, h)
	}
	w := discardWriter{header: http.Header{}}
	r := httptest.NewRequest(http.MethodGet, "/", nil)
	b.ReportAllocs()
	for b.Loop() {
		h.ServeHTTP(w, r)
	}
}

func BenchmarkSuccessBare(b *testing.B)    { benchmarkSuccess(b, nil, false) }
func BenchmarkSuccessWrapped(b *testing.B) { benchmarkSuccess(b, nil, true) }
func BenchmarkSuccessWrappedReporting(b *testing.B) {
	benchmarkSuccess(b, func(context.Context, Failure) {}, true)
}

// One in SampleEvery successes writes a line, so the allocation bound is on the others.
func TestSuccessFastPathAllocations(t *testing.T) {
	for want, report := range map[float64]func(context.Context, Failure){1: nil, 3: func(context.Context, Failure) {}} {
		options := Options{Server: "alloc", Report: report, limiter: &limiter{}}
		options.limiter.successes.Store(1)
		h := Wrap(options, http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(200) }))
		w := discardWriter{header: http.Header{}}
		r := httptest.NewRequest(http.MethodGet, "/", nil)
		if got := testing.AllocsPerRun(50, func() { h.ServeHTTP(w, r) }); got > want {
			t.Errorf("report=%v: %v allocations, want at most %v", report != nil, got, want)
		}
	}
}
