package connector

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"net"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

type carrierLineLog struct {
	mu    sync.Mutex
	lines bytes.Buffer
}

func (l *carrierLineLog) Enabled(context.Context, slog.Level) bool { return true }
func (l *carrierLineLog) WithAttrs([]slog.Attr) slog.Handler       { return l }
func (l *carrierLineLog) WithGroup(string) slog.Handler            { return l }
func (l *carrierLineLog) Handle(_ context.Context, record slog.Record) error {
	l.mu.Lock()
	defer l.mu.Unlock()
	WriteCarrierEvent(&l.lines, record)
	return nil
}

// line waits for the logged line holding every one of parts.
func (l *carrierLineLog) line(t *testing.T, parts ...string) string {
	t.Helper()
	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	if err := diagnosticlog.Flush(ctx); err != nil {
		t.Fatal(err)
	}
	l.mu.Lock()
	defer l.mu.Unlock()
next:
	for _, line := range strings.Split(l.lines.String(), "\n") {
		for _, part := range parts {
			if !strings.Contains(line+" ", part+" ") {
				continue next
			}
		}
		return line
	}
	t.Fatalf("no carrier line with %q in:\n%s", parts, l.lines.String())
	return ""
}

func captureCarrierLines(t *testing.T) *carrierLineLog {
	t.Helper()
	// Earlier tests' carriers count against the process limit.
	carrierEvents.mu.Lock()
	carrierEvents.window, carrierEvents.perCarrier, carrierEvents.total, carrierEvents.suppressed = time.Time{}, nil, 0, 0
	carrierEvents.mu.Unlock()
	log := &carrierLineLog{}
	previous := slog.Default()
	slog.SetDefault(slog.New(log))
	t.Cleanup(func() {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = diagnosticlog.Flush(ctx)
		slog.SetDefault(previous)
	})
	return log
}

// failingLink is a carrier's link whose network then fails with a chosen error.
type failingLink struct {
	net.Conn
	fail chan error
}

func (l *failingLink) Read(p []byte) (int, error) { return 0, <-l.fail }

func TestDataCarrierCloseWritesOneLineWithItsCause(t *testing.T) {
	log := captureCarrierLines(t)
	local, remote := net.Pipe()
	defer remote.Close()
	go func() { _, _ = io.Copy(io.Discard, remote) }()
	link := &failingLink{Conn: local, fail: make(chan error, 1)}
	identity := testDataCarrierIdentity()
	carrier, err := NewDataCarrierClient(t.Context(), link, DefaultDataCarrierConfig(), identity)
	if err != nil {
		t.Fatal(err)
	}
	link.fail <- &net.OpError{Op: "read", Net: "tcp", Err: syscall.ECONNRESET}
	select {
	case <-carrier.Done():
	case <-time.After(5 * time.Second):
		t.Fatal("the carrier survived its link failing")
	}
	line := log.line(t, "event=close", "carrier="+carrier.ID(), "cause=connection_reset")
	if !strings.HasPrefix(line, "pb data-carrier time=") || !strings.Contains(line, " level=INFO ") {
		t.Fatalf("not a structured Info line: %q", line)
	}
	if !strings.Contains(line, "reason=session_") || !strings.Contains(line, " open_streams=0 ") || !strings.Contains(line, " age_s=0") {
		t.Fatalf("reason, open streams or age missing: %q", line)
	}
	if !strings.Contains(line, "session="+carrierSessionHash(identity.SessionID)) || strings.Contains(line, "="+identity.SessionID+" ") {
		t.Fatalf("the session must be logged as its hash only: %q", line)
	}
}

func TestDataCarrierPoolDrainAndShutdownAreLogged(t *testing.T) {
	log := captureCarrierLines(t)
	client, _ := dataCarrierPair(t, DefaultDataCarrierConfig())
	client.peer.Store(&carrierPeer{edgeNode: "edge-eu-1", edgeIP: "2001:db8::7", transport: HTTP3})
	emitCarrierEvent(client.detail(CarrierEvent{Event: carrierEventDrain, Reason: carrierEventDrainByTheOld, Route: "route_1"}))
	log.line(t, "event=drain", "carrier="+client.ID(), "route=route_1", "edge_node=edge-eu-1", "edge_ip=2001:db8::7", "transport=http3", "reason=edge_draining")
	_ = client.closeFor(ClosePoolShutdown)
	line := log.line(t, "event=close", "carrier="+client.ID(), "reason=pool_shutdown")
	if strings.Contains(line, "cause=") {
		t.Fatalf("a close this side chose has no transport cause: %q", line)
	}
}

func TestWriteCarrierEventRefusesOtherRecordsAndAttributes(t *testing.T) {
	var out bytes.Buffer
	foreign := slog.NewRecord(time.Now(), slog.LevelInfo, CarrierEventMessage, 0)
	WriteCarrierEvent(&out, foreign)
	if out.Len() != 0 {
		t.Fatalf("a record from outside this package was written: %q", out.String())
	}
	log := captureCarrierLines(t)
	diagnosticlog.TryInfo(CarrierEventMessage, "event", "close", "reason", "a b\nforged=1", "token", "PRIVATE")
	line := log.line(t, "event=close", "reason=abforged1")
	if strings.Contains(line, "PRIVATE") || strings.Contains(line, "forged=") {
		t.Fatalf("an unknown attribute or a forged field reached the line: %q", line)
	}
}

func TestCarrierEventLimiterBoundsLinesAndKeepsCloses(t *testing.T) {
	var limiter carrierEventLimiter
	now := time.Unix(1000, 0)
	for i := range carrierEventsPerCarrier {
		if _, ok := limiter.admit("a", false, now); !ok {
			t.Fatalf("line %d of one carrier was refused", i)
		}
	}
	if _, ok := limiter.admit("a", false, now); ok {
		t.Fatal("one carrier exceeded its limit")
	}
	if suppressed, ok := limiter.admit("a", true, now); !ok || suppressed != 1 {
		t.Fatalf("a close was held back, or the drop was not counted: %v %d", ok, suppressed)
	}
	written := carrierEventsPerCarrier + 1
	for i := range 4 * carrierClosesPerProcess {
		if _, ok := limiter.admit(strings.Repeat("c", 1+i%200), true, now); ok {
			written++
		}
	}
	if written != carrierClosesPerProcess || len(limiter.perCarrier) > carrierEventsTracked {
		t.Fatalf("process limit: wrote %d, tracked %d", written, len(limiter.perCarrier))
	}
	if suppressed, ok := limiter.admit("a", false, now.Add(time.Minute)); !ok || suppressed == 0 {
		t.Fatalf("the next minute does not report what was dropped: %v %d", ok, suppressed)
	}
}

func TestCarrierEventSplitterForwardsOnlyCarrierLines(t *testing.T) {
	carrierLine := carrierEventPrefix + "time=x level=INFO event=close\n"
	input := "panic: boom\n" + carrierLine + "pb: other\npb data-" + "other\n" + carrierLine + "goroutine 1 [running]:"
	for _, size := range []int{1, 7, len(input)} {
		var events, rest bytes.Buffer
		splitter := NewCarrierEventSplitter(&events, &rest)
		for at := 0; at < len(input); at += size {
			chunk := input[at:min(at+size, len(input))]
			if n, err := splitter.Write([]byte(chunk)); err != nil || n != len(chunk) {
				t.Fatalf("write: %d %v", n, err)
			}
		}
		if events.String() != carrierLine+carrierLine {
			t.Fatalf("chunk %d: events %q", size, events.String())
		}
		if want := strings.ReplaceAll(input, carrierLine, ""); rest.String() != want {
			t.Fatalf("chunk %d: rest %q, want %q", size, rest.String(), want)
		}
	}
	var events, rest bytes.Buffer
	long := carrierEventPrefix + strings.Repeat("x", 4*carrierEventLineMax) + "\n"
	_, _ = NewCarrierEventSplitter(&events, &rest).Write([]byte(long))
	if events.Len() != 0 || rest.String() != long {
		t.Fatalf("an overlong line was not left in the tail: %d %d", events.Len(), rest.Len())
	}
}
