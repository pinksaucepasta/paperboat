package errorreport

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
	"github.com/pinksaucepasta/paperboat/shared/reporting"
)

// exporter is the fake backend: it records what it receives and answers after delay, like a slow HTTPS endpoint.
type exporter struct {
	*httptest.Server
	mu      sync.Mutex
	bodies  []string
	headers []http.Header
	done    []string      // bodies whose request was answered, as opposed to arrived
	block   chan struct{} // when set, every request waits for it to be closed
}

func newExporter(t *testing.T, delay time.Duration, block chan struct{}) *exporter {
	t.Helper()
	e := &exporter{block: block}
	e.Server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		data, _ := io.ReadAll(req.Body)
		e.mu.Lock()
		e.bodies = append(e.bodies, string(data))
		e.headers = append(e.headers, req.Header.Clone())
		e.mu.Unlock()
		time.Sleep(delay)
		if e.block != nil {
			<-e.block
		}
		e.mu.Lock()
		e.done = append(e.done, string(data))
		e.mu.Unlock()
		w.WriteHeader(http.StatusAccepted)
	}))
	t.Cleanup(e.Server.Close)
	return e
}

func (e *exporter) completed() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.done...)
}

func (e *exporter) received() []string {
	e.mu.Lock()
	defer e.mu.Unlock()
	return append([]string(nil), e.bodies...)
}

// productionReporter is the production constructor (the SDK's own HTTP transport) aimed at e, with logs and metrics.
func productionReporter(e *exporter) *Reporter {
	transport := sentry.NewHTTPTransport()
	transport.BufferSize = queueCapacity
	transport.Timeout = flushLimit
	return newSignalReporter(strings.Replace(e.URL, "http://", "http://public@", 1)+"/1", "test", transport, true, true, 1)
}

// processReporter is productionReporter as `pb` runs it: holding for the exit hand-off from the start.
func processReporter(e *exporter) *Reporter {
	r := productionReporter(e)
	r.HoldForHandoff()
	return r
}

// processReports is what every `pb` has queued at exit: the started operation, an error event and its metrics.
func processReports(r *Reporter) {
	ctx, finish := r.Start(context.Background(), "pb", "connect")
	r.CaptureFailure(ctx, "pb", "connect", "peer_connect", "transport_failed", syscall.EIO)
	r.Observe(ctx, "pb", "connect", "success", time.Millisecond)
	finish("success")
}

func requireSignals(t *testing.T, bodies []string) {
	t.Helper()
	joined := strings.Join(bodies, "\n")
	for _, kind := range []string{`"type":"event"`, `"type":"log"`, `"type":"transaction"`, `"type":"trace_metric"`} {
		if !strings.Contains(joined, kind) {
			t.Fatalf("missing %s in %d envelopes", kind, len(bodies))
		}
	}
}

// The daemon takes the reports: exit does not wait for the exporter, nothing is posted here, and every signal is in
// what was handed over.
func TestFlushHandingOffGivesTheReportsToTheDaemonWithoutTheNetwork(t *testing.T) {
	exporter := newExporter(t, 500*time.Millisecond, nil)
	r := processReporter(exporter)
	processReports(r)
	var handed [][]byte
	start := time.Now()
	r.FlushHandingOff(context.Background(), func(_ context.Context, envelopes [][]byte) error {
		handed = envelopes
		return nil
	})
	if elapsed := time.Since(start); elapsed > 100*time.Millisecond {
		t.Fatalf("exit took %v with a daemon taking the reports", elapsed)
	}
	if got := exporter.received(); len(got) != 0 {
		t.Fatalf("%d envelopes were posted in-process", len(got))
	}
	bodies := make([]string, len(handed))
	for i, envelope := range handed {
		bodies[i] = string(envelope)
	}
	requireSignals(t, bodies)
	if r.FlushStatus() != "drained" || r.SDKHTTPFailures() != 0 {
		t.Fatalf("status=%s failures=%d", r.FlushStatus(), r.SDKHTTPFailures())
	}
}

// No daemon (or one that refuses) is the one path that sends in-process: the exporter gets everything.
func TestFlushHandingOffSendsInProcessWhenTheDaemonDoesNotTakeThem(t *testing.T) {
	for name, handOff := range map[string]func(context.Context, [][]byte) error{
		"no daemon":      nil,
		"hand-off fails": func(context.Context, [][]byte) error { return errors.New("socket refused") },
	} {
		t.Run(name, func(t *testing.T) {
			exporter := newExporter(t, 150*time.Millisecond, nil)
			r := processReporter(exporter)
			processReports(r)
			start := time.Now()
			r.FlushHandingOff(context.Background(), handOff)
			if elapsed := time.Since(start); elapsed < 150*time.Millisecond {
				t.Fatalf("returned in %v before the exporter answered", elapsed)
			}
			requireSignals(t, exporter.received())
		})
	}
}

// An exporter that never answers is still bounded after a failed hand-off, as the in-process flush always was.
func TestFlushHandingOffStaysBoundedBehindAStuckExporter(t *testing.T) {
	block := make(chan struct{})
	exporter := newExporter(t, 0, block)
	t.Cleanup(func() { close(block) })
	r := processReporter(exporter)
	processReports(r)
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	defer cancel()
	start := time.Now()
	r.FlushHandingOff(ctx, func(context.Context, [][]byte) error { return errors.New("no daemon") })
	if elapsed := time.Since(start); elapsed > 3*time.Second {
		t.Fatalf("exit took %v behind a stuck exporter", elapsed)
	}
}

// More than the hand-off bound (or a request that cannot be held) is posted while flushing, not lost.
func TestExitHoldPassesWhatItCannotHoldToTheNetwork(t *testing.T) {
	var sent []int
	next := roundTripFunc(func(req *http.Request) (*http.Response, error) {
		sent = append(sent, int(req.ContentLength))
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})
	hold := &exitHold{next: next, holding: true}
	post := func(size int) {
		t.Helper()
		req, _ := http.NewRequest(http.MethodPost, "http://example.test/api/1/envelope/", bytes.NewReader(make([]byte, size)))
		response, err := hold.RoundTrip(req)
		if err != nil || response.StatusCode != 200 {
			t.Fatalf("size %d: %v", size, err)
		}
	}
	post(MaxHandoffBytes / 2)
	post(MaxHandoffBytes) // would pass the bound together with the first
	if len(sent) != 1 || sent[0] != MaxHandoffBytes {
		t.Fatalf("sent=%v", sent)
	}
	if held := hold.take(true); len(held) != 1 || len(held[0].body) != MaxHandoffBytes/2 {
		t.Fatalf("held=%d", len(held))
	}
	hold.done()
	post(10) // not holding any more
	if len(sent) != 2 {
		t.Fatalf("sent=%v", sent)
	}
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(req *http.Request) (*http.Response, error) { return f(req) }

// handedEnvelopes is what a CLI process hands over for processReports, produced by the real transport.
func handedEnvelopes(t *testing.T, e *exporter) [][]byte {
	t.Helper()
	r := processReporter(e)
	processReports(r)
	var handed [][]byte
	r.FlushHandingOff(context.Background(), func(_ context.Context, envelopes [][]byte) error {
		handed = envelopes
		return nil
	})
	if len(handed) == 0 {
		t.Fatal("nothing was handed over")
	}
	return handed
}

// The daemon sends what it accepts with its own destination and key, and exit waits for those sends.
func TestAcceptHandoffForwardsToTheDaemonsOwnBackend(t *testing.T) {
	exporter := newExporter(t, 0, nil)
	handed := handedEnvelopes(t, exporter)
	daemon := productionReporter(exporter)
	if err := daemon.AcceptHandoff(handed); err != nil {
		t.Fatal(err)
	}
	daemon.Flush(context.Background())
	got := exporter.received()
	if len(got) < len(handed) {
		t.Fatalf("forwarded %d of %d envelopes", len(got), len(handed))
	}
	requireSignals(t, got)
	for _, header := range exporter.headers {
		if !strings.Contains(header.Get("X-Sentry-Auth"), "sentry_key=public") || header.Get("Content-Type") != "application/x-sentry-envelope" {
			t.Fatalf("forwarded without the daemon's own auth: %v", header)
		}
	}
}

func TestAcceptHandoffRefusesWhatItCouldNotForwardSafely(t *testing.T) {
	exporter := newExporter(t, 0, nil)
	good := handedEnvelopes(t, exporter)[0]
	header := bytes.IndexByte(good, '\n')
	frame := func(items string) []byte { return append(append([]byte(nil), good[:header+1]...), items...) }
	many := make([][]byte, MaxHandoffEnvelopes+1)
	for i := range many {
		many[i] = good
	}
	for name, envelopes := range map[string][][]byte{
		"other DSN":      {bytes.Replace(good, []byte("public@"), []byte("other@"), 1)},
		"no DSN":         {append([]byte("{\"sent_at\":\"2026-01-01T00:00:00Z\"}"), good[header:]...)},
		"garbage":        {[]byte("not an envelope")},
		"empty envelope": {{}},
		"header only":    {frame("")},
		"unknown item":   {frame("{\"type\":\"attachment\",\"length\":1}\nx\n")},
		"short payload":  {frame("{\"type\":\"event\",\"length\":99}\nx\n")},
		"no envelopes":   nil,
		"too many":       many,
		"too large":      {append(append([]byte(nil), good...), make([]byte, MaxHandoffBytes)...)},
	} {
		daemon := productionReporter(exporter)
		if err := daemon.AcceptHandoff(envelopes); !errors.Is(err, ErrHandoffRefused) {
			t.Errorf("%s: err=%v", name, err)
		}
		daemon.Flush(context.Background())
	}
	if got := exporter.received(); len(got) != 0 {
		t.Fatalf("%d refused envelopes reached the backend", len(got))
	}
	if err := (&Reporter{}).AcceptHandoff([][]byte{good}); !errors.Is(err, ErrHandoffRefused) {
		t.Fatalf("a daemon with reporting off accepted a hand-off: %v", err)
	}
}

// The daemon forwards for every CLI process, so it bounds what it holds: past it, the sender posts by itself.
func TestAcceptHandoffIsBounded(t *testing.T) {
	block := make(chan struct{})
	stuck := newExporter(t, 0, block)
	t.Cleanup(func() { close(block) })
	good := handedEnvelopes(t, stuck)[:1]
	// The slot bound must be what refuses here, so the bytes of every envelope the loop can queue stay under the byte
	// cap (the envelope is ~5 KB; the byte cap is covered by TestAcceptHandoffByteCapRefusesAtomically).
	if len(good[0])*(handoffQueue+handoffWorkers+1) > handoffQueueBytes {
		t.Fatalf("a %d byte envelope would hit the byte cap before the %d slots", len(good[0]), handoffQueue)
	}
	// The real budgets stay: 600 envelopes a minute and 8 MiB hold every accept below, so only the queue refuses.
	daemon := productionReporter(stuck)
	accepted := 0
	for ; accepted < 3*handoffQueue; accepted++ {
		if daemon.AcceptHandoff(good) != nil {
			break
		}
	}
	// The refusal by the queue, after the rate check passed, charged nothing.
	if daemon.handoffEnvelopes != accepted || daemon.handoffBytes != accepted*len(good[0]) {
		t.Fatalf("charged %d envelopes and %d bytes for %d accepted: a queue refusal was charged",
			daemon.handoffEnvelopes, daemon.handoffBytes, accepted)
	}
	// The workers each hold one envelope off the queue while the backend is stuck.
	if accepted < handoffQueue || accepted > handoffQueue+handoffWorkers {
		t.Fatalf("queued %d envelopes behind a stuck backend, bound is %d", accepted, handoffQueue)
	}
}

// unlimitedRate gives the daemon this minute's budgets many times over, so only the queue bounds can refuse.
func unlimitedRate(r *Reporter) {
	pinMinute(&r.handoffWindow)
	r.handoffEnvelopes, r.handoffBytes = -1<<30, -1<<30
}

// pinMinute opens a fresh window now.
func pinMinute(c *reporting.MinuteCounter) {
	*c = reporting.MinuteCounter{}
	c.Roll(time.Now())
}

// The rate counts what a hand-off carries, not hand-offs: one carries up to MaxHandoffEnvelopes envelopes, so a
// hand-off count let through 8 times the envelopes. Past either budget the batch is refused whole and charges nothing.
func TestAcceptHandoffRateCountsEnvelopesAndBytes(t *testing.T) {
	fast := newExporter(t, 0, nil)
	good := handedEnvelopes(t, fast)[0]
	batch := make([][]byte, MaxHandoffEnvelopes)
	for i := range batch {
		batch[i] = good
	}
	size := MaxHandoffEnvelopes * len(good)
	fits := handoffEnvelopesPerMinute / MaxHandoffEnvelopes
	if fits*size >= handoffBytesPerMinute || size > MaxHandoffBytes {
		t.Fatalf("a %d byte batch would hit the byte budget before the envelope budget", size)
	}
	daemon := productionReporter(fast)
	// Each step re-pins the window to now, so a slow host cannot let a real minute pass between the steps.
	pin := func() { pinMinute(&daemon.handoffWindow) }
	drained := func() {
		deadline := time.Now().Add(10 * time.Second)
		for daemon.forward.bytes.Load() != 0 && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
	}
	for i := 0; i < fits; i++ {
		pin()
		if err := daemon.AcceptHandoff(batch); err != nil {
			t.Fatalf("hand-off %d of %d within the envelope budget was refused: %v", i+1, fits, err)
		}
		drained() // the queue bounds are not what this test is about
	}
	pin()
	if err := daemon.AcceptHandoff(batch); !errors.Is(err, ErrHandoffRefused) {
		t.Fatalf("hand-off %d, past %d envelopes a minute, was accepted: %v", fits+1, handoffEnvelopesPerMinute, err)
	}
	if daemon.handoffEnvelopes != fits*MaxHandoffEnvelopes || daemon.handoffBytes != fits*size {
		t.Fatalf("charged %d envelopes and %d bytes, want %d and %d: the refusal was charged",
			daemon.handoffEnvelopes, daemon.handoffBytes, fits*MaxHandoffEnvelopes, fits*size)
	}

	// The bytes budget refuses on its own, while the envelope budget would still let the batch through.
	pin()
	daemon.handoffEnvelopes, daemon.handoffBytes = 0, handoffBytesPerMinute-size+1
	if err := daemon.AcceptHandoff(batch); !errors.Is(err, ErrHandoffRefused) {
		t.Fatalf("a batch past the bytes budget was accepted: %v", err)
	}
	if daemon.handoffEnvelopes != 0 || daemon.handoffBytes != handoffBytesPerMinute-size+1 {
		t.Fatalf("a refusal by bytes charged %d envelopes, %d bytes", daemon.handoffEnvelopes, daemon.handoffBytes)
	}
	pin()
	daemon.handoffBytes = handoffBytesPerMinute - size
	if err := daemon.AcceptHandoff(batch); err != nil {
		t.Fatalf("a batch that fits the bytes budget exactly was refused: %v", err)
	}
	drained()

	// A new minute gives back both budgets.
	daemon.handoffEnvelopes, daemon.handoffBytes = handoffEnvelopesPerMinute, handoffBytesPerMinute
	daemon.handoffWindow = reporting.MinuteCounter{}
	if err := daemon.AcceptHandoff(batch); err != nil {
		t.Fatalf("a hand-off in a new minute was refused: %v", err)
	}
	if daemon.handoffEnvelopes != MaxHandoffEnvelopes || daemon.handoffBytes != size {
		t.Fatalf("the new minute charged %d envelopes, %d bytes", daemon.handoffEnvelopes, daemon.handoffBytes)
	}
	daemon.Flush(context.Background())
	if got, want := len(fast.completed()), (fits+2)*MaxHandoffEnvelopes; got != want {
		t.Fatalf("%d envelopes posted, want %d: a refused batch was queued", got, want)
	}
}

// What is held leaves on its own, so a long command and a killed process keep sending as they did.
func TestHeldReportsAreReleasedWithoutAnExit(t *testing.T) {
	exporter := newExporter(t, 0, nil)
	r := processReporter(exporter)
	r.hold.after = 50 * time.Millisecond
	processReports(r)
	deadline := time.Now().Add(5 * time.Second)
	for len(exporter.received()) == 0 && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if len(exporter.received()) == 0 {
		t.Fatal("held reports were never released")
	}
	r.Flush(context.Background())
	requireSignals(t, exporter.received())
}

// Flush of a holding process posts what it holds, so no caller of Flush loses reports.
func TestFlushPostsWhatTheProcessHolds(t *testing.T) {
	exporter := newExporter(t, 0, nil)
	r := processReporter(exporter)
	processReports(r)
	r.Flush(context.Background())
	requireSignals(t, exporter.received())
}

// A refused hand-off queues nothing: the sender posts the whole batch itself, so a partly queued one went out twice.
func TestAcceptHandoffRefusalQueuesNothing(t *testing.T) {
	block := make(chan struct{})
	var release sync.Once
	stuck := newExporter(t, 0, block)
	t.Cleanup(func() { release.Do(func() { close(block) }) })
	good := handedEnvelopes(t, stuck)[:1] // made for this backend's DSN, or the daemon refuses them all
	batch := [][]byte{good[0], good[0], good[0]}
	daemon := productionReporter(stuck)
	unlimitedRate(daemon) // the per-minute budgets are TestAcceptHandoffRateCountsEnvelopesAndBytes's
	accepted, refused := 0, 0
	for i := 0; i < handoffQueue && refused == 0; i++ {
		if err := daemon.AcceptHandoff(batch); err == nil {
			accepted += len(batch)
		} else {
			refused++
		}
	}
	if refused == 0 || accepted < handoffQueue-3 {
		t.Fatalf("accepted=%d refused=%d: the queue did not fill by accepting batches", accepted, refused)
	}
	release.Do(func() { close(block) })
	daemon.Flush(context.Background())
	if got := len(stuck.completed()); got != accepted {
		t.Fatalf("%d envelopes accepted, %d posted: the refused batch left some queued", accepted, got)
	}
}

// 60 back-to-back `pb` exits (3 envelopes each) against a slow backend are all accepted, and every envelope is
// posted once the backend answers: a burst makes no CLI fall back to its own POST, and loses nothing.
func TestAcceptHandoffTakesABurstOf60Commands(t *testing.T) {
	block := make(chan struct{})
	var release sync.Once
	slow := newExporter(t, 0, block)
	t.Cleanup(func() { release.Do(func() { close(block) }) })
	good := handedEnvelopes(t, slow)[:1]
	batch := [][]byte{good[0], good[0], good[0]}
	daemon := productionReporter(slow)
	for i := 0; i < 60; i++ {
		if err := daemon.AcceptHandoff(batch); err != nil {
			t.Fatalf("command %d of 60 was refused: %v", i+1, err)
		}
	}
	release.Do(func() { close(block) })
	daemon.Flush(context.Background())
	if got := len(slow.completed()); got != 60*len(batch) {
		t.Fatalf("%d of %d accepted envelopes posted", got, 60*len(batch))
	}
}

// The daemon bounds the bytes it holds, not only the envelopes: past handoffQueueBytes a batch is refused whole.
func TestAcceptHandoffByteCapRefusesAtomically(t *testing.T) {
	block := make(chan struct{})
	var release sync.Once
	stuck := newExporter(t, 0, block)
	t.Cleanup(func() { release.Do(func() { close(block) }) })
	good := handedEnvelopes(t, stuck)[0]
	const size = 100_000 // a valid envelope well under MaxHandoffBytes, so only the byte cap can refuse
	big := append(append([]byte(nil), good[:bytes.IndexByte(good, '\n')+1]...), fmt.Sprintf("{\"type\":\"event\",\"length\":%d}\n", size)...)
	big = append(append(big, make([]byte, size)...), '\n')
	daemon := productionReporter(stuck)
	unlimitedRate(daemon) // the per-minute budgets are TestAcceptHandoffRateCountsEnvelopesAndBytes's
	accepted := 0
	for i := 0; i < 2*handoffQueueBytes/MaxHandoffBytes; i++ {
		if err := daemon.AcceptHandoff([][]byte{good, big}); err != nil {
			if !errors.Is(err, ErrHandoffRefused) {
				t.Fatal(err)
			}
			break
		}
		accepted++
	}
	if accepted == 0 || accepted*(len(good)+len(big)) > handoffQueueBytes || (accepted+1)*(len(good)+len(big)) <= handoffQueueBytes {
		t.Fatalf("accepted %d batches of %d bytes, cap is %d", accepted, len(good)+len(big), handoffQueueBytes)
	}
	release.Do(func() { close(block) })
	// Every posted envelope gives its bytes back: a daemon that kept them would refuse every hand-off after ~2 MiB.
	deadline := time.Now().Add(10 * time.Second)
	for daemon.forward.bytes.Load() != 0 && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	if held := daemon.forward.bytes.Load(); held != 0 {
		t.Fatalf("%d bytes still counted after every accepted envelope was posted", held)
	}
	if got := len(stuck.completed()); got != 2*accepted {
		t.Fatalf("%d envelopes accepted, %d posted: the refused batch left some queued", 2*accepted, got)
	}
	if err := daemon.AcceptHandoff([][]byte{good, big}); err != nil {
		t.Fatalf("a drained daemon refused a hand-off: %v", err)
	}
	daemon.Flush(context.Background())
	if got := len(stuck.completed()); got != 2*accepted+2 {
		t.Fatalf("%d envelopes posted, want %d", got, 2*accepted+2)
	}
}

// 204 means Flush waits for the envelope: nothing accepted is dropped by a daemon that is shutting down.
func TestAcceptHandoffConcurrentWithFlushLosesNothing(t *testing.T) {
	exporter := newExporter(t, 5*time.Millisecond, nil)
	good := handedEnvelopes(t, exporter)[:1]
	daemon := productionReporter(exporter)
	unlimitedRate(daemon) // the per-minute budgets are TestAcceptHandoffRateCountsEnvelopesAndBytes's
	var accepted atomic.Int64
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < 200; j++ {
				if daemon.AcceptHandoff(good) == nil {
					accepted.Add(1)
				}
				time.Sleep(time.Millisecond)
			}
		}()
	}
	time.Sleep(20 * time.Millisecond)
	daemon.Flush(context.Background())
	got, sent := accepted.Load(), len(exporter.completed())
	if got == 0 || int64(sent) != got {
		t.Fatalf("%d envelopes accepted before Flush returned, %d posted", got, sent)
	}
	wg.Wait()
	if err := daemon.AcceptHandoff(good); !errors.Is(err, ErrHandoffRefused) {
		t.Fatalf("a flushed daemon accepted a hand-off: %v", err)
	}
	if after := accepted.Load(); after != got {
		t.Fatalf("%d envelopes accepted after Flush returned", after-got)
	}
}

// A release the 3 s timer starts during the exit flush is part of the flush: exit waits for its POSTs.
func TestExitWaitsForAReleaseStartedDuringTheFlush(t *testing.T) {
	for name, flush := range map[string]func(*Reporter){
		"hand-off failed": func(r *Reporter) {
			r.FlushHandingOff(context.Background(), func(context.Context, [][]byte) error { return errors.New("no daemon") })
		},
		"plain flush": func(r *Reporter) { r.Flush(context.Background()) },
	} {
		t.Run(name, func(t *testing.T) {
			exporter := newExporter(t, 300*time.Millisecond, nil)
			r := processReporter(exporter)
			r.hold.after = time.Millisecond
			processReports(r)
			flush(r)
			requireSignals(t, exporter.completed())
		})
	}
}

// A release can start while an exit's wait is already running with nothing under way (the 3 s timer fires during the
// flush). The two must not race: a WaitGroup Add at counter zero racing its Wait did (found by -race, so this test
// only means something under -race).
func TestExitHoldReleaseRacingAWaitIsSafe(t *testing.T) {
	next := roundTripFunc(func(*http.Request) (*http.Response, error) {
		return &http.Response{StatusCode: 200, Body: http.NoBody}, nil
	})
	for i := 0; i < 200; i++ {
		hold := &exitHold{next: next, holding: true}
		req, _ := http.NewRequest(http.MethodPost, "http://example.test/api/1/envelope/", bytes.NewReader([]byte("x")))
		if _, err := hold.RoundTrip(req); err != nil {
			t.Fatal(err)
		}
		released := make(chan struct{})
		go func() { hold.release(); close(released) }()
		hold.wait(context.Background())
		<-released
		hold.wait(context.Background())
	}
}
