package edgehttp

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/coder/websocket"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

type forwarded struct {
	size int
	at   time.Time
}

// A capped terminal stays responsive: while bulk output waits for its workspace's tokens, an interactive frame (input echo, resize)
// behind it is forwarded at once (within 100 ms of arriving), and the bulk it released early is repaid by the bulk that follows, so
// the workspace's average rate still holds.
func TestCappedTerminalKeepsInteractiveFramesResponsiveAndHoldsTheRate(t *testing.T) {
	throttles := newThrottles()
	const host = "machine.runtime.example.test"
	throttles.Set([]connectorprotocol.IngressThrottle{{Hostname: host, Workspace: "personal:one", BytesPerSecond: 128 << 10, Terminal: true}})
	var mu sync.Mutex
	var out []forwarded
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var workers sync.WaitGroup
	in, done := terminalPacing{throttles: throttles, host: host}.start(ctx, &workers, func(err error) { t.Errorf("pacing failed: %v", err) }, func(frame []byte) error {
		mu.Lock()
		out = append(out, forwarded{len(frame), time.Now()})
		mu.Unlock()
		return nil
	})
	started := time.Now()
	bulk := make([]byte, 16<<10)
	go func() {
		// Eight 16 KiB bulk frames at once (a program dumping output), then, while the pacer waits on them, interactive frames.
		for range 8 {
			in <- terminalFrame{payload: bulk}
		}
	}()
	var echoSent []time.Time
	for i := range 4 {
		time.Sleep(200 * time.Millisecond)
		echoSent = append(echoSent, time.Now())
		in <- terminalFrame{payload: make([]byte, 40+i)} // an echoed keystroke or a resize
	}
	// More bulk follows: what was released early for the echoes is repaid here, so the whole dump still runs at the throttled rate.
	for range 8 {
		in <- terminalFrame{payload: bulk}
	}
	close(in)
	<-done
	workers.Wait()

	mu.Lock()
	defer mu.Unlock()
	if len(out) != 20 {
		t.Fatalf("forwarded %d frames, want 20", len(out))
	}
	var small []forwarded
	var bulkBytes int
	var lastBulk time.Time
	for _, f := range out {
		if f.size < terminalInteractiveBytes {
			small = append(small, f)
		} else {
			bulkBytes += f.size
			lastBulk = f.at
		}
	}
	if len(small) != 4 {
		t.Fatalf("forwarded %d interactive frames, want 4", len(small))
	}
	for i, f := range small {
		if delay := f.at.Sub(echoSent[i]); delay > 100*time.Millisecond {
			t.Fatalf("interactive frame %d waited %v behind bulk output, want under 100 ms", i, delay)
		}
	}
	// 256 KiB at 128 KiB/s with a 32 KiB burst takes at least 1.75 s: the bulk released early for the interactive frames is repaid.
	if elapsed := lastBulk.Sub(started); bulkBytes != 256<<10 || elapsed < 1500*time.Millisecond {
		t.Fatalf("%d bytes of bulk output passed in %v, faster than the throttled rate allows", bulkBytes, elapsed)
	}
}

// Without a cap for the terminal's host nothing waits: frames pass as they come.
func TestUnthrottledTerminalIsNotPaced(t *testing.T) {
	throttles := newThrottles()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var workers sync.WaitGroup
	var count int
	var mu sync.Mutex
	in, done := terminalPacing{throttles: throttles, host: "machine.runtime.example.test"}.start(ctx, &workers, func(err error) { t.Errorf("pacing failed: %v", err) }, func([]byte) error {
		mu.Lock()
		count++
		mu.Unlock()
		return nil
	})
	started := time.Now()
	for range 20 {
		in <- terminalFrame{payload: make([]byte, 64<<10)}
	}
	close(in)
	<-done
	workers.Wait()
	if elapsed := time.Since(started); elapsed > 200*time.Millisecond || count != 20 {
		t.Fatalf("%d of 20 frames in %v, want all at once", count, elapsed)
	}
}

// Two sessions of one workspace share ONE bucket: opening a second tab does not double the cap. Both push 128 KiB at once through a
// 128 KiB/s cap (32 KiB burst); alone either would take about 0.75 s, together they take about 1.75 s. A session of another workspace
// is not slowed by them, and the workspace's allowance throttle (same workspace, not a terminal entry) is a bucket of its own.
func TestTerminalSessionsOfAWorkspaceShareOneCapBucket(t *testing.T) {
	throttles := newThrottles()
	throttles.Set([]connectorprotocol.IngressThrottle{
		{Hostname: "a.runtime.example.test", Workspace: "personal:one", BytesPerSecond: 128 << 10, Terminal: true},
		{Hostname: "b.runtime.example.test", Workspace: "personal:one", BytesPerSecond: 128 << 10, Terminal: true},
		{Hostname: "c.runtime.example.test", Workspace: "personal:two", BytesPerSecond: 128 << 10, Terminal: true},
		{Hostname: "preview.example.test", Workspace: "personal:one", BytesPerSecond: 1 << 10},
	})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	run := func(host string, frames int) (time.Duration, int) {
		var workers sync.WaitGroup
		var count int
		in, done := terminalPacing{throttles: throttles, host: host}.start(ctx, &workers, func(err error) { t.Errorf("pacing failed: %v", err) }, func([]byte) error {
			count++
			return nil
		})
		started := time.Now()
		for range frames {
			in <- terminalFrame{payload: make([]byte, 16<<10)}
		}
		close(in)
		<-done
		workers.Wait()
		return time.Since(started), count
	}
	var wg sync.WaitGroup
	var elapsedA, elapsedB time.Duration
	wg.Add(2)
	go func() { defer wg.Done(); elapsedA, _ = run("a.runtime.example.test", 8) }()
	go func() { defer wg.Done(); elapsedB, _ = run("b.runtime.example.test", 8) }()
	wg.Wait()
	if total := max(elapsedA, elapsedB); total < 1500*time.Millisecond {
		t.Fatalf("two sessions pushed 256 KiB through a 128 KiB/s cap in %v: the sessions do not share one bucket", total)
	}
	if other, _ := run("c.runtime.example.test", 2); other > 500*time.Millisecond {
		t.Fatalf("a session of another workspace waited %v behind the first workspace's cap", other)
	}
	// The allowance's 1 KiB/s throttle on the same workspace does not touch the terminals: the runs above would never finish otherwise.
}

// A key frame is not queued behind a bulk upload: bulk frames the browser sends (a paste, an upload) wait for tokens in the same pacer,
// and a keystroke arriving behind them is forwarded at once.
func TestKeystrokeIsNotQueuedBehindABulkUpload(t *testing.T) {
	throttles := newThrottles()
	const host = "machine.runtime.example.test"
	throttles.Set([]connectorprotocol.IngressThrottle{{Hostname: host, Workspace: "personal:one", BytesPerSecond: 64 << 10, Terminal: true}})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var workers sync.WaitGroup
	arrived := make(chan time.Time, 1)
	var key time.Time
	in, done := terminalPacing{throttles: throttles, host: host}.start(ctx, &workers, func(err error) {
		if !errors.Is(err, context.Canceled) { // the test cancels the pacer when it has its answer
			t.Errorf("pacing failed: %v", err)
		}
	}, func(frame []byte) error {
		if len(frame) == 3 {
			arrived <- time.Now()
		}
		return nil
	})
	go func() {
		for range 6 {
			in <- terminalFrame{payload: make([]byte, 32<<10)} // an upload far above the cap: seconds of tokens
		}
	}()
	time.Sleep(300 * time.Millisecond)
	key = time.Now()
	in <- terminalFrame{payload: []byte("ls\n")}
	select {
	case at := <-arrived:
		if delay := at.Sub(key); delay > 100*time.Millisecond {
			t.Fatalf("a keystroke waited %v behind the upload, want under 100 ms", delay)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("a keystroke was queued behind the bulk upload")
	}
	cancel()
	workers.Wait()
	_ = done
}

// A file transfer through the terminal counts toward the workspace's allowance and is slowed by it past the allowance; typing is
// neither counted nor slowed by it. The browser marks the records of its file-transfer requests (the edge cannot read the encrypted
// stream); the allowance's bucket is a separate entry from the terminal's cap, so only marked frames meet it.
func TestTerminalFileTransferCountsAndIsSlowedPastTheAllowanceTypingIsNot(t *testing.T) {
	throttles := newThrottles()
	const host = "machine.runtime.example.test"
	throttles.Set([]connectorprotocol.IngressThrottle{
		{Hostname: host, Workspace: "personal:one", BytesPerSecond: 10 << 20, Terminal: true}, // the anti-abuse cap, far above the test's rate
		{Hostname: "files:" + host, Workspace: "personal:one", BytesPerSecond: 64 << 10},      // the workspace past its allowance
	})
	run := func(frames []terminalFrame) (elapsed time.Duration, counted int) {
		ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
		defer cancel()
		var workers sync.WaitGroup
		pacing := terminalPacing{throttles: throttles, host: host, fileHost: "files:" + host, fileBytes: func(n int) { counted += n }}
		in, done := pacing.start(ctx, &workers, func(err error) { t.Errorf("pacing failed: %v", err) }, func([]byte) error { return nil })
		started := time.Now()
		for _, f := range frames {
			in <- f
		}
		close(in)
		<-done
		workers.Wait()
		return time.Since(started), counted
	}
	// 192 KiB of marked upload records at 64 KiB/s (32 KiB burst): at least 2.5 s, and every byte counted.
	var upload []terminalFrame
	for range 12 {
		upload = append(upload, terminalFrame{payload: make([]byte, 16<<10), file: true})
	}
	elapsed, counted := run(upload)
	if counted != 192<<10 || elapsed < 2*time.Second {
		t.Fatalf("upload: %d bytes counted in %v, want all 192 KiB counted and slowed to the allowance's rate", counted, elapsed)
	}
	// Typing and output (unmarked, however large) are never counted and never meet the allowance's bucket.
	var typing []terminalFrame
	for range 12 {
		typing = append(typing, terminalFrame{payload: make([]byte, 16<<10)}, terminalFrame{payload: []byte("ls\n")})
	}
	elapsed, counted = run(typing)
	if counted != 0 || elapsed > 500*time.Millisecond {
		t.Fatalf("typing and output: %d bytes counted in %v, want none counted and no slowdown", counted, elapsed)
	}
}

// A shared recording's visitor: the edge counts every byte the machine sends them, marked or not.
func TestCountedTerminalCountsWhatTheHostSends(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	accept := func(w http.ResponseWriter, r *http.Request) *websocket.Conn {
		c, err := websocket.Accept(w, r, nil)
		if err != nil {
			t.Error(err)
		}
		return c
	}
	dial := func(ctx context.Context, server *httptest.Server) *websocket.Conn {
		c, _, err := websocket.Dial(ctx, "ws"+strings.TrimPrefix(server.URL, "http"), nil)
		if err != nil {
			t.Error(err)
		}
		return c
	}
	for _, counted := range []bool{true, false} {
		upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			conn := accept(w, r)
			defer conn.CloseNow()
			_ = conn.Write(r.Context(), websocket.MessageBinary, make([]byte, 1000))
			_, _, _ = conn.Read(r.Context())
		}))
		hub := NewBrowserTerminalHub()
		identity := testEdgePreviewIdentity(1, 1)
		fence := BrowserTerminalRouteFence{Identity: identity, Revision: 1, AttachmentGeneration: 1}
		if err := hub.ActivateRoute("route_counted", fence); err != nil {
			t.Fatal(err)
		}
		sub, err := hub.Subscribe(BrowserTerminalSessionKey{RouteID: "route_counted", TerminalSessionID: "term_counted", ProcessGeneration: identity.ProcessGeneration}, fence, "browser_counted")
		if err != nil {
			t.Fatal(err)
		}
		var billed atomic.Int64
		edge := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			host := dial(r.Context(), upstream)
			_ = bridgeBrowserTerminal(r.Context(), accept(w, r), host, sub, nil, nil, terminalPacing{fileBytes: func(n int) { billed.Add(int64(n)) }, counted: counted})
		}))
		browser := dial(ctx, edge)
		if _, data, err := browser.Read(ctx); err != nil || len(data) != 1001 { // the stream byte and the frame
			t.Fatalf("counted %v: read %d bytes, %v", counted, len(data), err)
		}
		if got := billed.Load(); got != map[bool]int64{true: 1001}[counted] {
			t.Fatalf("counted %v: %d bytes counted", counted, got)
		}
		browser.CloseNow()
		sub.Close()
		hub.Close()
		edge.Close()
		upstream.Close()
	}
}

// The edge tells the browser's file-transfer records from the rest by the marker byte alone and strips it like the TLS marker.
func TestBrowserTerminalFileMarkerIsRecognised(t *testing.T) {
	if record, file, err := browserTerminalTLSMessagePayload([]byte{browserTerminalFileDiscriminator, 7, 8}); err != nil || !file || string(record) != string([]byte{7, 8}) {
		t.Fatalf("file record = %v %v %v", record, file, err)
	}
	if record, file, err := browserTerminalTLSMessagePayload([]byte{browserTerminalTLSDiscriminator, 7, 8}); err != nil || file || string(record) != string([]byte{7, 8}) {
		t.Fatalf("plain record = %v %v %v", record, file, err)
	}
	if _, _, err := browserTerminalTLSMessagePayload([]byte{browserTerminalSharedOutputDiscriminator, 7}); err == nil {
		t.Fatal("a shared-output marker was accepted from the browser")
	}
}

// A modified browser that sends bulk in small frames, or file bytes it did not mark, is still held to the workspace's 10 Mbit/s bucket
// (the cap): small frames are interactive only while the bucket is not deep in debt.
func TestUnmarkedSmallFramesAtWireSpeedStayUnderTheWorkspaceCap(t *testing.T) {
	throttles := newThrottles()
	const host = "machine.runtime.example.test"
	throttles.Set([]connectorprotocol.IngressThrottle{{Hostname: host, Workspace: "personal:one", BytesPerSecond: 256 << 10, Terminal: true}})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var workers sync.WaitGroup
	in, done := terminalPacing{throttles: throttles, host: host}.start(ctx, &workers, func(err error) { t.Errorf("pacing failed: %v", err) }, func([]byte) error { return nil })
	started := time.Now()
	for range 1024 { // 1 MiB in 1 KiB frames, none marked
		in <- terminalFrame{payload: make([]byte, terminalInteractiveBytes)}
	}
	close(in)
	<-done
	workers.Wait()
	// 1 MiB at 256 KiB/s less the 32 KiB burst and one second of grace is 2.7 s; unpaced it would take microseconds.
	if elapsed := time.Since(started); elapsed < 2*time.Second {
		t.Fatalf("1 MiB of small unmarked frames passed in %v, faster than the workspace cap allows", elapsed)
	}
}

// Small file records are counted and slowed past the allowance like bulk: a stream of tiny files must not count without slowing.
func TestSmallFileRecordsAreSlowedPastTheAllowance(t *testing.T) {
	throttles := newThrottles()
	const host = "machine.runtime.example.test"
	throttles.Set([]connectorprotocol.IngressThrottle{
		{Hostname: host, Workspace: "personal:one", BytesPerSecond: 10 << 20, Terminal: true},
		{Hostname: "files:" + host, Workspace: "personal:one", BytesPerSecond: 32 << 10},
	})
	var counted int
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var workers sync.WaitGroup
	pacing := terminalPacing{throttles: throttles, host: host, fileHost: "files:" + host, fileBytes: func(n int) { counted += n }}
	in, done := pacing.start(ctx, &workers, func(err error) { t.Errorf("pacing failed: %v", err) }, func([]byte) error { return nil })
	started := time.Now()
	for range 160 { // 160 KiB in 1 KiB file records
		in <- terminalFrame{payload: make([]byte, terminalInteractiveBytes), file: true}
	}
	close(in)
	<-done
	workers.Wait()
	if elapsed := time.Since(started); counted != 160<<10 || elapsed < 3*time.Second {
		t.Fatalf("%d bytes of small file records counted in %v, want all counted and slowed to 32 KiB/s (about 4 s)", counted, elapsed)
	}
}

// Files are not under the terminal cap in either direction; typing and output of the same terminal stay under it, and a file neither
// uses the cap up nor delays a keystroke.
func TestFilesAreNotUnderTheTerminalCap(t *testing.T) {
	throttles := newThrottles()
	const host = "machine.runtime.example.test"
	throttles.Set([]connectorprotocol.IngressThrottle{{Hostname: host, Workspace: "personal:one", BytesPerSecond: 64 << 10, Terminal: true}})
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	var workers sync.WaitGroup
	counted := 0
	in, done := terminalPacing{throttles: throttles, host: host, fileHost: "files:" + host, fileBytes: func(n int) { counted += n }}.start(ctx, &workers, func(err error) { t.Errorf("pacing failed: %v", err) }, func([]byte) error { return nil })
	started := time.Now()
	for range 640 { // 10 MiB: 160 s at the cap
		in <- terminalFrame{payload: make([]byte, 16<<10), file: true}
	}
	in <- terminalFrame{payload: []byte("k")}
	in <- terminalFrame{payload: make([]byte, 16<<10)} // output within the cap's burst: the file took none of it
	close(in)
	<-done
	workers.Wait()
	if elapsed := time.Since(started); elapsed > 2*time.Second || counted != 10<<20 {
		t.Fatalf("10 MiB of file records took %v with %d bytes counted", elapsed, counted)
	}
}

// One browser's file does not hold up another's terminal: each bridge waits for its own machine alone, and what it holds is bounded.
func TestAFileToASlowMachineHoldsUpNobodyAndIsBounded(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	var workers sync.WaitGroup
	defer func() { cancel(); workers.Wait() }()
	stuck := make(chan struct{})
	files, _ := terminalPacing{fileBytes: func(int) {}}.start(ctx, &workers, func(error) {}, func([]byte) error {
		select {
		case <-stuck:
		case <-ctx.Done():
		}
		return ctx.Err()
	})
	taken := 0
	for full := false; !full; {
		select {
		case files <- terminalFrame{payload: make([]byte, 16<<10), file: true}:
			taken++
		case <-time.After(200 * time.Millisecond):
			full = true
		}
		if taken > 32 {
			t.Fatal("a machine that takes nothing leaves the edge reading its browser's file on")
		}
	}
	typed := make(chan struct{}, 1)
	keys, _ := terminalPacing{}.start(ctx, &workers, func(error) {}, func([]byte) error { typed <- struct{}{}; return nil })
	keys <- terminalFrame{payload: []byte("k")}
	select {
	case <-typed:
	case <-time.After(time.Second):
		t.Fatal("another browser's key waited behind the file")
	}
}

// A changed browser that hides small frames behind its bulk is still slowed: past the allowance for file records, and under the
// terminal cap for frames it did not mark, also when a frame of the other bucket is what waits in front of them.
func TestSmallFramesBehindBulkDoNotEscapeTheirBucket(t *testing.T) {
	const host = "machine.runtime.example.test"
	bulk := func(file bool) []terminalFrame {
		return []terminalFrame{{payload: make([]byte, 64<<10), file: file}, {payload: make([]byte, 64<<10), file: file}, {payload: []byte("x")}}
	}
	for name, tc := range map[string]struct {
		files, terminal int64 // bytes per second
		frames          []terminalFrame
	}{
		"file records":                       {1 << 20, 100 << 20, bulk(true)},
		"file records behind terminal bulk":  {1 << 20, 100 << 10, append([]terminalFrame{{payload: make([]byte, terminalInteractiveBytes+1)}}, bulk(true)...)},
		"terminal bulk behind a file record": {100 << 10, 1 << 20, append([]terminalFrame{{payload: make([]byte, 100), file: true}}, bulk(false)...)},
	} {
		t.Run(name, func(t *testing.T) {
			t.Parallel()
			throttles := newThrottles()
			throttles.Set([]connectorprotocol.IngressThrottle{
				{Hostname: host, Workspace: "personal:one", BytesPerSecond: tc.terminal, Terminal: true},
				{Hostname: "files:" + host, Workspace: "personal:one", BytesPerSecond: tc.files},
			})
			ctx, cancel := context.WithTimeout(context.Background(), 40*time.Second)
			defer cancel()
			var workers sync.WaitGroup
			in, done := terminalPacing{throttles: throttles, host: host, fileHost: "files:" + host}.start(ctx, &workers, func(err error) { t.Errorf("pacing failed: %v", err) }, func([]byte) error { return nil })
			started := time.Now()
			for range 13 << 20 / (128 << 10) {
				for _, frame := range tc.frames {
					in <- frame
				}
			}
			close(in)
			<-done
			workers.Wait()
			if elapsed := time.Since(started); elapsed < 2*time.Second { // 13 s of bytes, 10 s of them released
				t.Fatalf("13 MiB passed in %v at 1 MiB/s", elapsed)
			}
		})
	}
}

// While a frame waits for a deep debt, small frames behind it are not read without end, and tiny ones count for what they hold.
func TestSmallFramesBehindADeepDebtAreNotReadAheadWithoutEnd(t *testing.T) {
	const host = "machine.runtime.example.test"
	for name, frame := range map[string]terminalFrame{
		"interactive":       {payload: make([]byte, terminalInteractiveBytes)},
		"tiny file records": {payload: []byte("x"), file: true},
	} {
		t.Run(name, func(t *testing.T) {
			throttles := newThrottles()
			throttles.Set([]connectorprotocol.IngressThrottle{{Hostname: "files:" + host, Workspace: "personal:one", BytesPerSecond: 64 << 10}})
			throttles.Reserve("files:"+host, 2<<20) // 32 s of debt
			ctx, cancel := context.WithCancel(context.Background())
			var workers sync.WaitGroup
			in, _ := terminalPacing{throttles: throttles, host: host, fileHost: "files:" + host}.start(ctx, &workers, func(error) {}, func([]byte) error { return nil })
			in <- terminalFrame{payload: make([]byte, 64<<10), file: true}
			taken := 0
			for stopped := false; !stopped && taken <= terminalReadAheadBytes/512; {
				select {
				case in <- frame:
					taken++
				case <-time.After(300 * time.Millisecond):
					stopped = true
				}
			}
			cancel()
			workers.Wait()
			if taken > terminalReadAheadBytes/512 {
				t.Fatalf("%d small frames read ahead while the bulk waits", taken)
			}
		})
	}
}

// Bulk read ahead stays within the bound over many waits, not only within one.
func TestReadAheadDoesNotGrowFromWaitToWait(t *testing.T) {
	throttles := newThrottles()
	const host = "machine.runtime.example.test"
	throttles.Set([]connectorprotocol.IngressThrottle{{Hostname: "files:" + host, Workspace: "personal:one", BytesPerSecond: 1 << 20}})
	ctx, cancel := context.WithCancel(context.Background())
	var workers sync.WaitGroup
	var sent atomic.Int64
	in, _ := terminalPacing{throttles: throttles, host: host, fileHost: "files:" + host}.start(ctx, &workers, func(error) {}, func(frame []byte) error {
		sent.Add(int64(len(frame)))
		return nil
	})
	most := int64(0)
	for taken := int64(0); taken < 2<<20; { // about 2 s
		in <- terminalFrame{payload: make([]byte, 32<<10), file: true}
		taken += 32 << 10
		most = max(most, taken-sent.Load())
	}
	cancel()
	workers.Wait()
	if most > terminalReadAheadBytes+64<<10 {
		t.Fatalf("%d bytes held", most)
	}
}
