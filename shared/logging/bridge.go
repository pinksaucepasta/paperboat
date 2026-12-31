// Package logging is the one logger setup of every Paperboat binary. It wraps a binary's own slog handler, which
// keeps writing exactly what it wrote before, and hands each Error record (and each Warn record carrying Report) to
// the component's error reporter, so nobody writes a reporting call next to a log call.
//
// The caller never waits for reporting: a forwarded record is read into a small content-free event, put on a bounded
// queue without blocking, and sent from one background goroutine. A full queue drops the record and counts it.
// Repeats from one source line are limited (reporting.FloodGuard), and the reporter applies its own limits behind
// that.
//
// An event carries no text of the record: see reporting.LogEvent. A failure the code already reported explicitly is
// not sent again when its record is logged with a context from reporting.MarkReported, and a record that reporting
// itself logs (from the reporting, logging or sentry packages, or from inside a sink) never becomes an event.
//
// Prior art: Tailscale's types/logger RateLimitedFn (limit per format string, report what was held back) and its
// logtail's bounded, lossy upload buffer; sentry-go's sentryslog handler forwards every attribute and sends on the
// caller's goroutine, so it fits neither the privacy rules nor the forwarding path here.
package logging

import (
	"cmp"
	"context"
	"log/slog"
	"maps"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
	"github.com/pinksaucepasta/paperboat/shared/httpaccess"
	"github.com/pinksaucepasta/paperboat/shared/redact"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

const (
	queueDepth = 64
	// queuedErrorText bounds the error text a queued record holds; redact.ErrorText reads no more than this.
	queuedErrorText = 4096
	// closeLimit bounds how long Close waits for queued records, so a stalled sink cannot hold a process exit.
	closeLimit = 500 * time.Millisecond

	reportKey = "report_error"
)

// Options adjust a Bridge.
type Options struct {
	// Classify names the causes of the binary's own error types, as reporting.Options does.
	Classify []reporting.NodeClassifier
}

// Bridge carries log records to one reporting.LogSink.
type Bridge struct {
	sink     atomic.Pointer[sinkBox]
	classify []reporting.NodeClassifier
	queue    chan item
	stop     chan struct{}
	stopped  atomic.Bool
	start    sync.Once
	started  atomic.Bool
	stopOnce sync.Once
	dropped  atomic.Uint64
	flood    *reporting.FloodGuard
	// delivering is true while the worker is inside the sink.
	delivering atomic.Bool
	// reportedDrops is the part of dropped already carried by a sent event; only the worker uses it.
	reportedDrops uint64
}

type sinkBox struct{ sink reporting.LogSink }

type item struct {
	event reporting.LogEvent
	sink  reporting.LogSink
	// pc is the record's call site; the worker resolves it to a source line.
	pc uintptr
	// errorText is the record's error's own text, read on the caller's goroutine. It never leaves the bridge: the
	// worker reduces it to the event's ErrorMessage.
	errorText string
	barrier   chan struct{}
}

// New returns a bridge; sink may be nil until Attach (records before that are not reported).
func New(sink reporting.LogSink, options Options) *Bridge {
	b := &Bridge{classify: options.Classify, queue: make(chan item, queueDepth), stop: make(chan struct{}), flood: reporting.NewFloodGuard("")}
	b.Attach(sink)
	return b
}

// Attach sets where records go.
func (b *Bridge) Attach(sink reporting.LogSink) {
	if sink == nil {
		b.sink.Store(nil)
		return
	}
	b.sink.Store(&sinkBox{sink: sink})
}

// Dropped counts records lost because the queue was full.
func (b *Bridge) Dropped() uint64 { return b.dropped.Load() }

var process atomic.Pointer[Bridge]

// Install makes b the process bridge, which every Wrap handler uses.
func Install(b *Bridge) (restore func()) {
	previous := process.Swap(b)
	return func() { process.CompareAndSwap(b, previous) }
}

// Start installs a new process bridge to sink. The returned function sends what is queued, within closeLimit, and
// uninstalls it; call it before closing the reporter.
func Start(sink reporting.LogSink) (stop func()) {
	b := New(sink, Options{})
	restore := Install(b)
	return func() {
		b.Close()
		restore()
	}
}

// Flush waits, within ctx, until the records queued on the process bridge so far have reached its sink.
func Flush(ctx context.Context) {
	if b := process.Load(); b != nil {
		b.Flush(ctx)
	}
}

// Wrap returns a handler that writes through inner and reports through the process bridge installed at the time of
// each record, so loggers built before Start (or in tests without one) need nothing else.
func Wrap(inner slog.Handler) slog.Handler { return &handler{inner: inner} }

// Handler is Wrap bound to this bridge.
func (b *Bridge) Handler(inner slog.Handler) slog.Handler { return &handler{inner: inner, bridge: b} }

// Flush waits, within ctx, until the records queued so far have reached the sink.
func (b *Bridge) Flush(ctx context.Context) {
	// The worker starts with the first record: without one there is nothing to wait for.
	if b.stopped.Load() || !b.started.Load() {
		return
	}
	barrier := make(chan struct{})
	select {
	case b.queue <- item{barrier: barrier}:
	case <-ctx.Done():
		return
	case <-b.stop:
		return
	}
	select {
	case <-barrier:
	case <-ctx.Done():
	case <-b.stop:
	}
}

// Close flushes within closeLimit and stops the bridge; later records are written locally only.
func (b *Bridge) Close() {
	ctx, cancel := context.WithTimeout(context.Background(), closeLimit)
	defer cancel()
	b.Flush(ctx)
	b.stopped.Store(true)
	b.stopOnce.Do(func() { close(b.stop) })
}

func (b *Bridge) run() {
	b.start.Do(func() {
		b.started.Store(true)
		go b.work()
	})
}

func (b *Bridge) work() {
	for {
		select {
		case <-b.stop:
			return
		case next := <-b.queue:
			if next.barrier != nil {
				close(next.barrier)
				continue
			}
			b.send(next)
		}
	}
}

func (b *Bridge) send(next item) {
	// A broken sink must never take the process down from a goroutine nobody can recover.
	defer func() { _ = recover() }()
	event := next.event
	if next.pc != 0 {
		frame, _ := runtime.CallersFrames([]uintptr{next.pc}).Next()
		if reportingItself(frame.Function) {
			return
		}
		if frame.File != "" {
			event.SourceFile, event.SourceFunction, event.SourceLine = reporting.SafeSourceFile(frame.File), reporting.SafeSourceFunction(frame.Function), frame.Line
		}
	}
	// One limit per call site before the sink does any work for the record (the sink applies the same limit again,
	// across restarts where it keeps state).
	admitted, suppressed := b.flood.AdmitLog(reporting.LogSource(event), 0)
	if !admitted {
		return
	}
	dropped := b.dropped.Load()
	event.Suppressed = uint64(suppressed) + dropped - b.reportedDrops
	b.reportedDrops = dropped
	event.ErrorMessage = redact.ErrorText(next.errorText)
	b.deliver(next.sink, event)
}

// deliver calls the sink. It is a frame of its own so that insideDelivery can recognise a record logged under it.
//
//go:noinline
func (b *Bridge) deliver(sink reporting.LogSink, event reporting.LogEvent) {
	b.delivering.Store(true)
	defer b.delivering.Store(false)
	sink.CaptureLog(event)
}

// deliverFrame ends the name of Bridge.deliver as a stack frame.
const deliverFrame = "/shared/logging.(*Bridge).deliver"

// insideDelivery reports whether the calling goroutine is the worker inside a sink.
func insideDelivery() bool {
	var callers [128]uintptr
	frames := runtime.CallersFrames(callers[:runtime.Callers(2, callers[:])])
	for {
		frame, more := frames.Next()
		if strings.HasSuffix(frame.Function, deliverFrame) {
			return true
		}
		if !more {
			return false
		}
	}
}

// reportingPackages are the code that reports: an event about what it logs could only repeat its own failure.
var reportingPackages = []string{
	"github.com/pinksaucepasta/paperboat/shared/reporting.",
	"github.com/pinksaucepasta/paperboat/shared/logging.",
	"github.com/getsentry/sentry-go.",
	"github.com/getsentry/sentry-go/",
}

func reportingItself(function string) bool {
	for _, prefix := range reportingPackages {
		if strings.HasPrefix(function, prefix) {
			return true
		}
	}
	return false
}

// Failure reports a failure that writes no log line of its own through the process bridge, as an Error logged where
// Failure was called; skip moves that place up the stack, so a helper names its caller. Nothing is read from err but
// its Projection. It is as cheap and non-blocking as a log call, and it honours reporting.MarkReported.
func Failure(ctx context.Context, skip int, err error, reference string) {
	b := process.Load()
	if b == nil || b.stopped.Load() {
		return
	}
	box := b.sink.Load()
	if box == nil {
		return
	}
	// This event is the failed request's one report. Where nothing sends events, the HTTP wrapper files its own.
	if box.sink.LogReporting() {
		httpaccess.MarkReported(ctx)
	}
	var caller [1]uintptr
	runtime.Callers(2+skip, caller[:])
	record := slog.NewRecord(time.Now(), slog.LevelError, "", caller[0])
	if err != nil {
		record.AddAttrs(slog.Any("error", err))
	}
	if reference != "" {
		record.AddAttrs(slog.String("reference", reference))
	}
	(&handler{bridge: b}).forward(ctx, record)
}

type handler struct {
	inner  slog.Handler
	bridge *Bridge
	// preset holds what the attributes bound by With contribute to an event.
	preset preset
}

// preset is the reportable content of a set of attributes. Nothing else of an attribute is ever read.
type preset struct {
	err       error
	reference string
	report    bool
	fields    map[string]string // of log lines
}

func (p *preset) read(attr slog.Attr) {
	switch kind := attr.Value.Kind(); {
	case kind == slog.KindAny || kind == slog.KindLogValuer:
		// A LogValuer is never resolved: only a value that is itself an error is classified.
		if err, ok := attr.Value.Any().(error); ok && p.err == nil {
			p.err = err
		}
	case kind == slog.KindString:
		if attr.Key == "support_reference" || attr.Key == "reference" {
			if value := attr.Value.String(); reporting.ValidReference(value) {
				p.reference = value
			}
		}
	case kind == slog.KindBool:
		if attr.Key == reportKey && attr.Value.Bool() {
			p.report = true
		}
	}
}

func (h *handler) Enabled(ctx context.Context, level slog.Level) bool {
	return h.inner.Enabled(ctx, level)
}

func (h *handler) Handle(ctx context.Context, record slog.Record) error {
	if record.Level >= slog.LevelWarn {
		h.forward(ctx, record)
	}
	if record.Level >= slog.LevelInfo {
		h.line(ctx, record)
	}
	return h.inner.Handle(ctx, record)
}

func (h *handler) WithAttrs(attrs []slog.Attr) slog.Handler {
	next := &handler{inner: h.inner.WithAttrs(attrs), bridge: h.bridge, preset: h.preset}
	next.preset.fields = maps.Clone(h.preset.fields)
	for _, attr := range attrs {
		next.preset.read(attr)
		if value := reporting.LineField(attr); value != "" {
			if next.preset.fields == nil {
				next.preset.fields = map[string]string{}
			}
			next.preset.fields[attr.Key] = value
		}
	}
	return next
}

func (h *handler) WithGroup(name string) slog.Handler {
	return &handler{inner: h.inner.WithGroup(name), bridge: h.bridge, preset: h.preset}
}

func (h *handler) forward(ctx context.Context, record slog.Record) {
	b := h.bridge
	if b == nil {
		b = process.Load()
	}
	if b == nil || b.stopped.Load() {
		return
	}
	box := b.sink.Load()
	if box == nil {
		return
	}
	warning := record.Level < slog.LevelError
	if warning && !h.preset.report && !asksReport(record) {
		return
	}
	if reporting.Reported(ctx) || !box.sink.LogReporting() {
		return
	}
	// Under a flood the queue is full: count the loss before spending anything on the record.
	if len(b.queue) == cap(b.queue) {
		b.dropped.Add(1)
		return
	}
	// Only while the worker is in the sink can this record come from there. The stack walk costs a few microseconds,
	// so it comes after the queue check: a stalled sink keeps delivering set for as long as the queue stays full.
	if b.delivering.Load() && insideDelivery() {
		return
	}
	next, ok := b.read(ctx, record, h.preset)
	if !ok {
		return
	}
	next.sink, next.event.Warning = box.sink, warning
	b.run()
	select {
	case b.queue <- next:
	default:
		b.dropped.Add(1)
	}
}

const ownCode = "github.com/pinksaucepasta/paperboat/"

// line gives the record to a sink that takes log lines. Only what our own code logged: its messages are fixed words.
func (h *handler) line(ctx context.Context, record slog.Record) {
	b := h.bridge
	if b == nil {
		b = process.Load()
	}
	if b == nil || b.stopped.Load() {
		return
	}
	box := b.sink.Load()
	if box == nil {
		return
	}
	sink, ok := box.sink.(reporting.LineSink)
	if !ok {
		return
	}
	frame, _ := runtime.CallersFrames([]uintptr{record.PC}).Next()
	if !strings.HasPrefix(frame.Function, ownCode) || reportingItself(frame.Function) || !sink.AdmitLine() {
		return
	}
	line := reporting.Line{At: record.Time, Level: "info", Message: record.Message, Fields: map[string]string{}}
	if record.Level >= slog.LevelError {
		line.Level = "error"
	} else if record.Level >= slog.LevelWarn {
		line.Level = "warn"
	}
	values := h.preset
	maps.Copy(line.Fields, values.fields)
	record.Attrs(func(attr slog.Attr) bool {
		values.read(attr)
		if value := reporting.LineField(attr); value != "" {
			line.Fields[attr.Key] = value
		}
		return true
	})
	line.Reference = cmp.Or(reporting.SupportReference(ctx), supportref.FromContext(ctx), values.reference)
	if values.err != nil {
		projection := reporting.Project(values.err, reporting.Options{Classify: b.classify})
		line.Fields["cause"], line.Fields["error_type"] = projection.Cause, projection.ErrorType
		text := reporting.RawErrorText(values.err)
		line.Fields["error"] = redact.ErrorText(text[:min(len(text), queuedErrorText)])
	}
	sink.CaptureLine(line)
}

func asksReport(record slog.Record) bool {
	found := false
	record.Attrs(func(attr slog.Attr) bool {
		found = attr.Key == reportKey && attr.Value.Kind() == slog.KindBool && attr.Value.Bool()
		return !found
	})
	return found
}

// read takes everything the event needs from the record while the caller still owns its values: the error is
// classified here, never later on another goroutine. It is false for a failure that is no event: a cancellation,
// which the reporter never captures, or a refusal already explained locally (diagnosticlog.QuietFailure).
func (b *Bridge) read(ctx context.Context, record slog.Record, values preset) (item, bool) {
	record.Attrs(func(attr slog.Attr) bool {
		values.read(attr)
		return true
	})
	projection := reporting.Projection{Cause: "internal", ErrorType: "error"}
	if values.err != nil {
		if diagnosticlog.QuietFailure(values.err) {
			return item{}, false
		}
		projection = reporting.Project(values.err, reporting.Options{Classify: b.classify})
		if projection.Cause == "context_canceled" {
			return item{}, false
		}
	}
	reference := reporting.SupportReference(ctx)
	if reference == "" {
		reference = supportref.FromContext(ctx)
	}
	if reference == "" {
		reference = values.reference
	}
	errorText := reporting.RawErrorText(values.err)
	if len(errorText) > queuedErrorText {
		errorText = strings.Clone(errorText[:queuedErrorText])
	}
	event := reporting.LogEvent{At: record.Time, SupportReference: reference, Projection: projection}
	return item{event: event, pc: record.PC, errorText: errorText}, true
}
