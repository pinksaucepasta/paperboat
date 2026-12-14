package logging_test

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"log/slog"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/logging"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

type fakeSink struct {
	mu       sync.Mutex
	events   []reporting.LogEvent
	disabled atomic.Bool
	// block, when not nil, stalls every CaptureLog until it is closed.
	block chan struct{}
}

func (s *fakeSink) LogReporting() bool { return !s.disabled.Load() }
func (s *fakeSink) CaptureLog(event reporting.LogEvent) {
	if s.block != nil {
		<-s.block
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = append(s.events, event)
}
func (s *fakeSink) all() []reporting.LogEvent {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]reporting.LogEvent(nil), s.events...)
}

func newBridge(t *testing.T, sink reporting.LogSink) (*logging.Bridge, *slog.Logger) {
	t.Helper()
	bridge := logging.New(sink, logging.Options{})
	t.Cleanup(bridge.Close)
	return bridge, slog.New(bridge.Handler(slog.NewJSONHandler(io.Discard, nil)))
}

func flush(t *testing.T, bridge *logging.Bridge) {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	bridge.Flush(ctx)
	if ctx.Err() != nil {
		t.Fatal("bridge did not flush")
	}
}

func TestErrorRecordBecomesExactlyOneEvent(t *testing.T) {
	sink := &fakeSink{}
	bridge, logger := newBridge(t, sink)
	logger.Debug("debug record")
	logger.Info("info record")
	logger.Warn("warn record", "error", errors.New("ignored"))
	logger.Error("relay mesh directory could not be cleared", "error", fmt.Errorf("clear: %w", fs.ErrPermission))
	flush(t, bridge)
	events := sink.all()
	if len(events) != 1 {
		t.Fatalf("events=%d %+v", len(events), events)
	}
	event := events[0]
	if event.Warning || event.Projection.Cause != "permission_denied" {
		t.Fatalf("event=%+v", event)
	}
	if event.SourceFile != "bridge_test.go" || event.SourceLine == 0 || !strings.Contains(event.SourceFunction, "TestErrorRecordBecomesExactlyOneEvent") {
		t.Fatalf("source=%q %q %d", event.SourceFile, event.SourceFunction, event.SourceLine)
	}
}

func TestWarnIsReportedOnlyWithTheExplicitAttribute(t *testing.T) {
	sink := &fakeSink{}
	bridge, logger := newBridge(t, sink)
	logger.Warn("plain warning")
	logger.Warn("opted in on the record", slog.Bool("report_error", true))
	logger.With(slog.Bool("report_error", true)).Warn("opted in on the logger")
	logger.Info("info never reports", slog.Bool("report_error", true))
	flush(t, bridge)
	events := sink.all()
	if len(events) != 2 || !events[0].Warning || !events[1].Warning || events[0].SourceLine == events[1].SourceLine {
		t.Fatalf("events=%+v", events)
	}
}

func TestRepeatedRecordsAreLimitedBySourceLine(t *testing.T) {
	sink := &fakeSink{}
	bridge, logger := newBridge(t, sink)
	for i := 0; i < 50; i++ {
		logger.Error(fmt.Sprintf("a message that differs every time: %d", i))
		if i%16 == 0 {
			flush(t, bridge)
		}
	}
	flush(t, bridge)
	if events := sink.all(); len(events) != 3 {
		t.Fatalf("repeats sent=%d want the burst of 3", len(events))
	}
	logger.Error("another failure")
	flush(t, bridge)
	events := sink.all()
	if len(events) != 4 || events[3].SourceLine == events[0].SourceLine {
		t.Fatalf("another source line was held back: %+v", events)
	}
}

func TestNothingIsReportedWithoutAnEnabledSink(t *testing.T) {
	var out bytes.Buffer
	disabled := &fakeSink{}
	disabled.disabled.Store(true)
	for name, sink := range map[string]reporting.LogSink{"none": nil, "disabled": disabled, "disabled reporter": &reporting.Reporter{}, "nil reporter": (*reporting.Reporter)(nil)} {
		bridge := logging.New(sink, logging.Options{})
		slog.New(bridge.Handler(slog.NewTextHandler(&out, nil))).Error("failure with " + name)
		flush(t, bridge)
		bridge.Close()
		if bridge.Dropped() != 0 {
			t.Fatalf("%s: dropped=%d", name, bridge.Dropped())
		}
	}
	if len(disabled.all()) != 0 {
		t.Fatalf("a disabled sink got %+v", disabled.all())
	}
	// A wrapped logger with no process bridge only writes.
	slog.New(logging.Wrap(slog.NewTextHandler(&out, nil))).Error("no bridge installed")
	if got := strings.Count(out.String(), "level=ERROR"); got != 5 {
		t.Fatalf("local lines=%d:\n%s", got, out.String())
	}
}

func TestExplicitlyReportedRecordIsNotSentAgain(t *testing.T) {
	sink := &fakeSink{}
	bridge, logger := newBridge(t, sink)
	logger.ErrorContext(reporting.MarkReported(context.Background()), "already captured")
	flush(t, bridge)
	if len(sink.all()) != 0 {
		t.Fatalf("events=%+v", sink.all())
	}
}

func TestCanceledAndQuietFailuresAreNotEvents(t *testing.T) {
	sink := &fakeSink{}
	bridge, logger := newBridge(t, sink)
	logger.Error("stopped", "error", fmt.Errorf("serve: %w", context.Canceled))
	logger.Error("held back", "error", quietError{})
	flush(t, bridge)
	if len(sink.all()) != 0 {
		t.Fatalf("events=%+v", sink.all())
	}
}

type quietError struct{}

func (quietError) Error() string      { return "refused while backing off" }
func (quietError) QuietFailure() bool { return true }

type secretValuer struct{ resolved *atomic.Bool }

func (v secretValuer) LogValue() slog.Value {
	v.resolved.Store(true)
	return slog.StringValue("secret-from-valuer")
}

func TestNoAttributeValueOrSensitiveTextReachesTheEvent(t *testing.T) {
	const (
		email  = "person@example.com"
		dsn    = "https://0123456789abcdef0123456789abcdef@glitchtip.example.com/4"
		token  = "pbt_9f8e7d6c5b4a39281706f5e4d3c2b1a0"
		cookie = "paperboat_session=Zm9vYmFyc2VjcmV0"
		path   = "/home/person/.paperboat/credential"
	)
	sink := &fakeSink{}
	var local bytes.Buffer
	bridge := logging.New(sink, logging.Options{})
	t.Cleanup(bridge.Close)
	resolved := &atomic.Bool{}
	logger := slog.New(bridge.Handler(discardValues{slog.NewTextHandler(&local, nil)}))
	logger.With("owner", email).Error("sign in failed for "+email+" using "+token+" "+cookie+" at "+dsn+" reading "+path,
		"error", errors.New(dsn+" "+token), "cookie", cookie, "dsn", dsn, "lazy", secretValuer{resolved}, "reference", token, "support_reference", email)
	flush(t, bridge)
	events := sink.all()
	if len(events) != 1 {
		t.Fatalf("events=%d", len(events))
	}
	got := fmt.Sprintf("%+v", events[0])
	for _, secret := range []string{email, "person", "example.com", token, "pbt_", "paperboat_session", "Zm9v", "glitchtip", "0123456789abcdef", "/home", "secret-from-valuer"} {
		if strings.Contains(got, secret) {
			t.Errorf("event carries %q: %s", secret, got)
		}
	}
	if resolved.Load() {
		t.Error("the bridge resolved a LogValuer")
	}
}

// discardValues keeps the local handler from resolving the lazy attribute, so the test sees only what the bridge does.
type discardValues struct{ slog.Handler }

func (h discardValues) Handle(context.Context, slog.Record) error { return nil }
func (h discardValues) WithAttrs([]slog.Attr) slog.Handler        { return h }

func TestSupportReferenceComesFromContextThenAttributes(t *testing.T) {
	sink := &fakeSink{}
	bridge, logger := newBridge(t, sink)
	service, invocation, attribute, preset := reporting.Reference(), supportref.New(), reporting.Reference(), reporting.Reference()
	logger.ErrorContext(reporting.WithSupportReference(context.Background(), service), "from the service context", "reference", attribute)
	logger.ErrorContext(supportref.WithContext(context.Background(), invocation), "from the invocation context")
	logger.Error("from the record", "reference", attribute)
	logger.With("support_reference", preset).Error("from the logger")
	logger.Error("none")
	flush(t, bridge)
	var got []string
	for _, event := range sink.all() {
		got = append(got, event.SupportReference)
	}
	if want := []string{service, invocation, attribute, preset, ""}; fmt.Sprint(got) != fmt.Sprint(want) {
		t.Fatalf("references=%v want %v", got, want)
	}
}

func TestStalledSinkNeverBlocksTheCaller(t *testing.T) {
	sink := &fakeSink{block: make(chan struct{})}
	bridge := logging.New(sink, logging.Options{})
	logger := slog.New(bridge.Handler(slog.NewJSONHandler(io.Discard, nil)))
	done := make(chan struct{})
	go func() {
		defer close(done)
		for i := 0; i < 20_000; i++ {
			logger.Error("stalled transport", "error", io.ErrUnexpectedEOF)
		}
	}()
	select {
	case <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("logging blocked on a stalled sink")
	}
	if bridge.Dropped() < 19_000 {
		t.Fatalf("dropped=%d", bridge.Dropped())
	}
	// A process exit is not held by the stalled sink either.
	started := time.Now()
	bridge.Close()
	if elapsed := time.Since(started); elapsed > 3*time.Second {
		t.Fatalf("Close took %s", elapsed)
	}
	close(sink.block)
	logger.Error("after close")
}

func TestConcurrentLoggingAndCloseAreSafe(t *testing.T) {
	sink := &fakeSink{}
	bridge := logging.New(sink, logging.Options{})
	logger := slog.New(bridge.Handler(slog.NewJSONHandler(io.Discard, nil)))
	var group sync.WaitGroup
	for worker := 0; worker < 8; worker++ {
		group.Add(1)
		go func() {
			defer group.Done()
			for i := 0; i < 500; i++ {
				logger.With("worker", worker).WithGroup("g").Error("concurrent failure", "i", i)
			}
		}()
	}
	bridge.Close()
	group.Wait()
}

func TestStartInstallsTheProcessBridgeAndSendsWhatIsQueued(t *testing.T) {
	sink := &fakeSink{}
	logger := logging.JSON(io.Discard) // built before Start, as package-level loggers are
	stop := logging.Start(sink)
	logger.Error("logged just before exit")
	stop()
	if events := sink.all(); len(events) != 1 {
		t.Fatalf("events=%d", len(events))
	}
	logger.Error("after stop")
	if events := sink.all(); len(events) != 1 {
		t.Fatalf("events after stop=%d", len(events))
	}
}

func TestWrappedHandlerWritesWhatTheInnerHandlerWrites(t *testing.T) {
	write := func(wrap func(slog.Handler) slog.Handler) string {
		var out bytes.Buffer
		inner := slog.NewTextHandler(&out, &slog.HandlerOptions{Level: slog.LevelInfo, ReplaceAttr: func(_ []string, attr slog.Attr) slog.Attr {
			if attr.Key == slog.TimeKey {
				return slog.Attr{}
			}
			return attr
		}})
		logger := slog.New(wrap(inner))
		logger.Debug("hidden")
		logger.Info("information", "a", 1)
		logger.With("component", "x").WithGroup("g").Error("failure", "error", errors.New("exact text stays local"), "quoted", "a b")
		logger.ErrorContext(reporting.MarkReported(context.Background()), "marked changes nothing")
		return out.String()
	}
	bridge := logging.New(&fakeSink{}, logging.Options{})
	t.Cleanup(bridge.Close)
	if plain, wrapped := write(func(h slog.Handler) slog.Handler { return h }), write(bridge.Handler); plain != wrapped {
		t.Fatalf("output changed:\n%s\nvs\n%s", plain, wrapped)
	}
}

func TestSetDefaultKeepsTheBuiltInLine(t *testing.T) {
	writer, prefix, flags, previous := log.Writer(), log.Prefix(), log.Flags(), slog.Default()
	t.Cleanup(func() {
		slog.SetDefault(previous)
		log.SetOutput(writer)
		log.SetPrefix(prefix)
		log.SetFlags(flags)
	})
	var out bytes.Buffer
	log.SetOutput(&out)
	log.SetFlags(0)
	emit := func() string {
		out.Reset()
		slog.Debug("hidden")
		slog.Info("plain")
		slog.Warn("tunnel_forward_failed", "reference", "support_x", "error", "read: connection reset", "n", 3, "empty", "")
		slog.Error("with error value", "error", fmt.Errorf("wrapped: %w", io.EOF), "multi", "a\nb", "took", 3*time.Second)
		slog.With("component", "paperboat-edge", "q", `say "hi"`).Info("preset", slog.Group("g", "k", "v"))
		slog.Default().WithGroup("outer").With("a", 1).Error("grouped", "b", true)
		slog.Default().WithGroup("unused").Info("group without attributes")
		slog.Info("record keys that look built in", "msg", "m", "level", "l", "time", "t")
		log.Printf("standard log line %d", 7)
		return out.String()
	}
	builtIn := emit()
	sink := &fakeSink{}
	stop := logging.Start(sink)
	t.Cleanup(stop)
	restore := logging.SetDefault()
	wrapped := emit()
	logging.Flush(context.Background())
	restore()
	if builtIn != wrapped {
		t.Fatalf("output changed:\n--- built in\n%s--- wrapped\n%s", builtIn, wrapped)
	}
	// The two Error lines, each at its own source line in this test.
	events := sink.all()
	if len(events) != 2 || events[0].SourceLine == events[1].SourceLine || !strings.Contains(events[0].SourceFunction, "TestSetDefaultKeepsTheBuiltInLine") {
		t.Fatalf("reported %+v", events)
	}
	if after := emit(); after != builtIn {
		t.Fatalf("restore changed the output:\n%s", after)
	}
}

// reportFailureOf stands for a helper that reports for its caller.
func reportFailureOf(ctx context.Context, err error, reference string) {
	logging.Failure(ctx, 1, err, reference)
}

func TestFailureIsAnEventOfItsCallersLine(t *testing.T) {
	logging.Failure(context.Background(), 0, io.ErrUnexpectedEOF, "") // no process bridge: nothing happens
	sink := &fakeSink{}
	stop := logging.Start(sink)
	defer stop()
	reference := reporting.Reference()
	logging.Failure(context.Background(), 0, fmt.Errorf("open /home/person/secret: %w", fs.ErrPermission), reference)
	reportFailureOf(context.Background(), io.ErrUnexpectedEOF, "not a reference")
	reportFailureOf(context.TODO(), nil, "")
	logging.Failure(reporting.MarkReported(context.Background()), 0, io.ErrUnexpectedEOF, "")
	logging.Failure(context.Background(), 0, context.Canceled, "")
	logging.Flush(context.Background())
	events := sink.all()
	if len(events) != 3 {
		t.Fatalf("events=%+v", events)
	}
	lines := map[int]bool{}
	for _, event := range events {
		lines[event.SourceLine] = true
		if event.SourceFile != "bridge_test.go" || !strings.HasSuffix(event.SourceFunction, "TestFailureIsAnEventOfItsCallersLine") {
			t.Fatalf("source=%q %q %d", event.SourceFile, event.SourceFunction, event.SourceLine)
		}
	}
	if len(lines) != 3 || events[0].SupportReference != reference || events[0].Projection.Cause != "permission_denied" || events[1].SupportReference != "" {
		t.Fatalf("events=%+v", events)
	}
}

// loggingSink logs an Error about its own work from inside CaptureLog, as a failing sink would.
type loggingSink struct {
	fakeSink
	logger *slog.Logger
	// entered receives one value per call, and each call then waits for release.
	entered, release chan struct{}
}

func (s *loggingSink) CaptureLog(event reporting.LogEvent) {
	s.fakeSink.CaptureLog(event)
	s.logger.Error("the sink could not send", "error", io.ErrClosedPipe)
	if s.entered != nil {
		s.entered <- struct{}{}
		<-s.release
	}
}

func TestRecordsLoggedInsideTheSinkAreNotEvents(t *testing.T) {
	sink := &loggingSink{entered: make(chan struct{}, 8), release: make(chan struct{})}
	bridge := logging.New(sink, logging.Options{})
	t.Cleanup(bridge.Close)
	sink.logger = slog.New(bridge.Handler(slog.NewTextHandler(io.Discard, nil)))
	sink.logger.Error("first failure")
	<-sink.entered
	// Another goroutine's failure while the sink is busy is still an event.
	sink.logger.Error("second failure, from elsewhere")
	close(sink.release)
	flush(t, bridge)
	flush(t, bridge)
	events := sink.all()
	if len(events) != 2 {
		t.Fatalf("events=%d, want the two failures and nothing about the sink: %+v", len(events), events)
	}
}

// The forwarding path logs below Error; run with -benchmem and compare each pair.
func BenchmarkHandler(b *testing.B) {
	inner := func() slog.Handler { return slog.NewJSONHandler(io.Discard, nil) }
	bridge := logging.New(&fakeSink{}, logging.Options{})
	defer bridge.Close()
	stalled := &fakeSink{block: make(chan struct{})}
	full := logging.New(stalled, logging.Options{})
	defer func() { close(stalled.block); full.Close() }()
	disabled := &fakeSink{}
	disabled.disabled.Store(true)
	off := logging.New(disabled, logging.Options{})
	defer off.Close()
	err := io.ErrUnexpectedEOF
	for _, level := range []slog.Level{slog.LevelDebug, slog.LevelInfo, slog.LevelWarn, slog.LevelError} {
		for _, variant := range []struct {
			name    string
			handler slog.Handler
		}{{"plain", inner()}, {"bridge", bridge.Handler(inner())}, {"bridge_queue_full", full.Handler(inner())}, {"bridge_reporting_off", off.Handler(inner())}} {
			if level < slog.LevelError && (variant.name == "bridge_queue_full" || variant.name == "bridge_reporting_off") {
				continue
			}
			logger := slog.New(variant.handler)
			b.Run(level.String()+"/"+variant.name, func(b *testing.B) {
				b.ReportAllocs()
				ctx := context.Background()
				for b.Loop() {
					logger.LogAttrs(ctx, level, "tunnel_forward_failed", slog.String("reference", "support_x"), slog.Any("error", err))
				}
			})
		}
	}
}
