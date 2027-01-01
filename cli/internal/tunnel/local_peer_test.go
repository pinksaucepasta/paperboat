package tunnel

import (
	"bytes"
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
)

type localPeerRemote struct {
	net.Conn
	mu             sync.Mutex
	rows, cols     uint16
	closeOnWait    bool
	runtimeVersion string
}

func (c *localPeerRemote) Resize(rows, cols uint16) error {
	c.mu.Lock()
	c.rows, c.cols = rows, cols
	c.mu.Unlock()
	return nil
}
func (c *localPeerRemote) Wait() (int, error) {
	if c.closeOnWait {
		_ = c.Conn.Close()
	}
	return 7, nil
}
func (c *localPeerRemote) CloseWrite() error              { return nil }
func (c *localPeerRemote) TerminalRuntimeVersion() string { return c.runtimeVersion }

type localPeerExecRemote struct {
	*localPeerRemote
	events              chan ExecEvent
	cancelled, detached bool
	signal              string
}

type cursorPeerRemote struct {
	*localPeerRemote
	cursor *LocalPeerCursorBridge
	reads  int
}

func (c *cursorPeerRemote) Read(value []byte) (int, error) {
	c.reads++
	switch c.reads {
	case 1:
		copy(value, "abcdef")
		c.cursor.RecordSequence(6)
		return 6, nil
	default:
		c.cursor.RecordSequence(9)
		return 0, io.EOF
	}
}

func TestLocalPeerCursorAdvancesOnlyAfterOutputConsumption(t *testing.T) {
	localClient, localServer := net.Pipe()
	remoteServer, remotePeer := net.Pipe()
	defer remotePeer.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cursor := &LocalPeerCursorBridge{}
	cursor.RecordSequence(2)
	cursor.RecordReplayGap(1, 2, 2)
	served := make(chan error, 1)
	go func() {
		served <- ServeLocalPeerTerminalConn(ctx, localServer, &cursorPeerRemote{localPeerRemote: &localPeerRemote{Conn: remoteServer}, cursor: cursor}, cursor)
	}()
	sequences := make(chan int, 4)
	gaps := make(chan localPeerReplayGapPayload, 1)
	connection, err := NewLocalPeerConn(localClient, func(sequence int) { sequences <- sequence }, func(requested, earliest, latest uint64) {
		gaps <- localPeerReplayGapPayload{requested, earliest, latest}
	})
	if err != nil {
		t.Fatal(err)
	}
	if n, err := connection.Read(nil); n != 0 || err != nil || len(sequences) != 0 {
		t.Fatalf("zero read=(%d,%v) pending sequences=%d", n, err, len(sequences))
	}
	buffer := make([]byte, 1)
	for index := 0; index < 5; index++ {
		if _, err := io.ReadFull(connection, buffer); err != nil {
			t.Fatal(err)
		}
		if index == 0 {
			if sequence := <-sequences; sequence != 2 {
				t.Fatalf("baseline sequence=%d", sequence)
			}
		}
		if len(sequences) != 0 {
			t.Fatalf("cursor advanced before data drained")
		}
	}
	if _, err := io.ReadFull(connection, buffer); err != nil {
		t.Fatal(err)
	}
	if sequence := <-sequences; sequence != 6 {
		t.Fatalf("data sequence=%d", sequence)
	}
	readDone := make(chan error, 1)
	go func() { _, readErr := connection.Read(buffer); readDone <- readErr }()
	select {
	case sequence := <-sequences:
		if sequence != 9 {
			t.Fatalf("final sequence=%d", sequence)
		}
	case <-time.After(time.Second):
		t.Fatal("final sequence was not delivered")
	}
	cancel()
	select {
	case readErr := <-readDone:
		if !errors.Is(readErr, io.EOF) {
			t.Fatalf("final read error=%v", readErr)
		}
	case <-time.After(time.Second):
		t.Fatal("final read did not unblock")
	}
	select {
	case gap := <-gaps:
		if gap != (localPeerReplayGapPayload{1, 2, 2}) {
			t.Fatalf("gap=%v", gap)
		}
	default:
		t.Fatal("gap was not delivered")
	}
	_ = connection.Close()
	select {
	case <-served:
	case <-time.After(time.Second):
		t.Fatal("bridge did not stop")
	}
}

func TestLocalPeerDebugConnCarriesCursor(t *testing.T) {
	localClient, localServer := net.Pipe()
	remoteServer, remotePeer := net.Pipe()
	defer remotePeer.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cursor := &LocalPeerCursorBridge{}
	cursor.RecordSequence(2)
	served := make(chan error, 1)
	go func() {
		remote := &cursorPeerRemote{localPeerRemote: &localPeerRemote{Conn: remoteServer, runtimeVersion: "runtime-1"}, cursor: cursor}
		served <- ServeLocalPeerDebugTerminalConn(ctx, localServer, remote, cursor)
	}()
	sequences := []int{}
	connection, err := newLocalPeerDebugConn(localClient, func(sequence int) { sequences = append(sequences, sequence) }, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := TerminalRuntimeVersion(connection); got != "runtime-1" {
		t.Fatalf("runtime version=%q", got)
	}
	output := make([]byte, 6)
	if _, err := io.ReadFull(connection, output); err != nil || string(output) != "abcdef" {
		t.Fatalf("output=%q err=%v", output, err)
	}
	if len(sequences) != 2 || sequences[0] != 2 || sequences[1] != 6 {
		t.Fatalf("sequences=%v", sequences)
	}
	cancel()
	_ = connection.Close()
	select {
	case <-served:
	case <-time.After(time.Second):
		t.Fatal("debug bridge did not stop")
	}
}

func (c *localPeerExecRemote) Events() <-chan ExecEvent { return c.events }
func (c *localPeerExecRemote) Cancel() error {
	c.mu.Lock()
	c.cancelled = true
	c.mu.Unlock()
	return nil
}
func (c *localPeerExecRemote) Signal(signal string) error {
	c.mu.Lock()
	c.signal = signal
	c.mu.Unlock()
	return nil
}
func (c *localPeerExecRemote) Detach() error {
	c.mu.Lock()
	c.detached = true
	c.mu.Unlock()
	return nil
}

func TestLocalPeerConnectionsPreserveRuntimeVersion(t *testing.T) {
	localClient, localServer := net.Pipe()
	remoteServer, remotePeer := net.Pipe()
	remote := &localPeerRemote{Conn: remoteServer, runtimeVersion: "2026.08.27.65"}
	served := make(chan error, 1)
	go func() { served <- ServeLocalPeerDebugTerminalConn(context.Background(), localServer, remote, nil) }()
	connection, err := newLocalPeerDebugConn(localClient, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := TerminalRuntimeVersion(connection); got != "2026.08.27.65" {
		t.Fatalf("local runtime version=%q", got)
	}
	_ = connection.Close()
	_ = remotePeer.Close()
	select {
	case <-served:
	case <-time.After(time.Second):
		t.Fatal("local peer server did not stop")
	}
}

func TestLocalPeerDebugConnPreservesFirstFrameFromDaemonWithoutMetadata(t *testing.T) {
	localClient, localServer := net.Pipe()
	remoteServer, remotePeer := net.Pipe()
	served := make(chan error, 1)
	go func() {
		served <- ServeLocalPeerTerminalConn(context.Background(), localServer, &localPeerRemote{Conn: remoteServer}, nil)
	}()
	go func() { _, _ = remotePeer.Write([]byte("banner")) }()
	connection, err := newLocalPeerDebugConn(localClient, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if got := TerminalRuntimeVersion(connection); got != "" {
		t.Fatalf("runtime version=%q", got)
	}
	buffer := make([]byte, len("banner"))
	if _, err := io.ReadFull(connection, buffer); err != nil || string(buffer) != "banner" {
		t.Fatalf("first frame=%q err=%v", buffer, err)
	}
	_ = connection.Close()
	_ = remotePeer.Close()
	select {
	case <-served:
	case <-time.After(time.Second):
		t.Fatal("local peer server did not stop")
	}
}

func TestLocalPeerConnPreservesDataResizeAndWait(t *testing.T) {
	localClient, localServer := net.Pipe()
	remoteServer, remotePeer := net.Pipe()
	remote := &localPeerRemote{Conn: remoteServer}
	remote.closeOnWait = true
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- ServeLocalPeerTerminalConn(ctx, localServer, remote, nil) }()
	connection, err := NewLocalPeerConn(localClient, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := connection.(ExecConn); ok {
		t.Fatal("ordinary local connection exposed exec controls")
	}
	defer connection.Close()
	defer remotePeer.Close()
	if _, err := connection.Write([]byte("input")); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, 5)
	if _, err := remotePeer.Read(buffer); err != nil || string(buffer) != "input" {
		t.Fatalf("input=%q err=%v", buffer, err)
	}
	go func() { _, _ = remotePeer.Write([]byte("output")) }()
	buffer = make([]byte, 6)
	if _, err := connection.Read(buffer); err != nil || string(buffer) != "output" {
		t.Fatalf("output=%q err=%v", buffer, err)
	}
	if err := connection.Resize(24, 80); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		remote.mu.Lock()
		rows, cols := remote.rows, remote.cols
		remote.mu.Unlock()
		if rows == 24 && cols == 80 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	remote.mu.Lock()
	rows, cols := remote.rows, remote.cols
	remote.mu.Unlock()
	if rows != 24 || cols != 80 {
		t.Fatalf("resize=%dx%d", rows, cols)
	}
	if code, err := connection.Wait(); err != nil || code != 7 {
		t.Fatalf("wait=%d err=%v", code, err)
	}
	_ = connection.Close()
	select {
	case <-served:
	case <-time.After(time.Second):
		t.Fatal("local peer server did not stop")
	}
}

type blockingWaitRemote struct {
	*localPeerRemote
	release chan struct{}
}

type blockingWaitExecRemote struct {
	*localPeerExecRemote
	release chan struct{}
}

func (r *blockingWaitExecRemote) Wait() (int, error) {
	<-r.release
	return 0, nil
}

func (r *blockingWaitRemote) Wait() (int, error) {
	<-r.release
	_ = r.Conn.Close()
	return 0, nil
}

func TestServeLocalPeerConnWaitDoesNotBlockControlFrames(t *testing.T) {
	localClient, localServer := net.Pipe()
	remoteServer, remotePeer := net.Pipe()
	remote := &blockingWaitRemote{localPeerRemote: &localPeerRemote{Conn: remoteServer}, release: make(chan struct{})}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- ServeLocalPeerTerminalConn(ctx, localServer, remote, nil) }()
	connection, err := NewLocalPeerConn(localClient, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	defer remotePeer.Close()

	waitDone := make(chan struct{})
	go func() {
		_, _ = connection.Wait()
		close(waitDone)
	}()
	if err := connection.Resize(31, 101); err != nil {
		t.Fatal(err)
	}
	if _, err := connection.Write([]byte("input-after-wait")); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, len("input-after-wait"))
	if _, err := io.ReadFull(remotePeer, buffer); err != nil || string(buffer) != "input-after-wait" {
		t.Fatalf("input=%q err=%v", buffer, err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		remote.mu.Lock()
		rows, cols := remote.rows, remote.cols
		remote.mu.Unlock()
		if rows == 31 && cols == 101 {
			break
		}
		time.Sleep(time.Millisecond)
	}
	remote.mu.Lock()
	rows, cols := remote.rows, remote.cols
	remote.mu.Unlock()
	if rows != 31 || cols != 101 {
		t.Fatalf("resize=%dx%d", rows, cols)
	}
	close(remote.release)
	select {
	case <-waitDone:
	case <-time.After(time.Second):
		t.Fatal("wait did not complete")
	}
	_ = connection.Close()
	select {
	case <-served:
	case <-time.After(time.Second):
		t.Fatal("local peer server did not stop")
	}
}

func TestLocalExecPeerConnPreservesEventsAndControls(t *testing.T) {
	localClient, localServer := net.Pipe()
	remoteServer, remotePeer := net.Pipe()
	remote := &localPeerExecRemote{localPeerRemote: &localPeerRemote{Conn: remoteServer}, events: make(chan ExecEvent, 1)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- ServeLocalPeerTerminalConn(ctx, localServer, remote, nil) }()
	connection, err := NewLocalExecPeerConn(localClient)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	defer remotePeer.Close()
	remote.events <- ExecEvent{OperationID: "operation_1", EventSequence: 1, Stream: "stderr", Data: []byte("failure")}
	select {
	case event := <-connection.Events():
		if event.OperationID != "operation_1" || event.Stream != "stderr" || string(event.Data) != "failure" {
			t.Fatalf("event=%+v", event)
		}
	case <-time.After(time.Second):
		t.Fatal("exec event timed out")
	}
	if err := connection.Cancel(); err != nil {
		t.Fatal(err)
	}
	if err := connection.Signal("TERM"); err != nil {
		t.Fatal(err)
	}
	if err := connection.Detach(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(time.Second)
	for time.Now().Before(deadline) {
		remote.mu.Lock()
		ready := remote.cancelled && remote.detached && remote.signal == "TERM"
		remote.mu.Unlock()
		if ready {
			break
		}
		time.Sleep(time.Millisecond)
	}
	remote.mu.Lock()
	cancelled, detached, signal := remote.cancelled, remote.detached, remote.signal
	remote.mu.Unlock()
	if !cancelled || !detached || signal != "TERM" {
		t.Fatalf("cancelled=%t detached=%t signal=%q", cancelled, detached, signal)
	}
	_ = connection.Close()
	select {
	case <-served:
	case <-time.After(time.Second):
		t.Fatal("local exec server did not stop")
	}
}

func TestLocalExecPeerConnWaitSurvivesRemoteEOFAfterTerminalEvent(t *testing.T) {
	localClient, localServer := net.Pipe()
	remoteServer, remotePeer := net.Pipe()
	remote := &localPeerExecRemote{localPeerRemote: &localPeerRemote{Conn: remoteServer}, events: make(chan ExecEvent, 2)}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- ServeLocalPeerTerminalConn(ctx, localServer, remote, nil) }()
	connection, err := NewLocalExecPeerConn(localClient)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	remote.events <- ExecEvent{OperationID: "operation_1", Stream: "stdout", Data: []byte("out")}
	remote.events <- ExecEvent{OperationID: "operation_1", Stream: "stderr", Data: []byte("err")}
	remote.events <- ExecEvent{OperationID: "operation_1", State: "exited", Result: &ExecResult{Code: 7}}
	want := []ExecEvent{{Stream: "stdout", Data: []byte("out")}, {Stream: "stderr", Data: []byte("err")}, {State: "exited", Result: &ExecResult{Code: 7}}}
	for _, expected := range want {
		select {
		case event := <-connection.Events():
			if event.Stream != expected.Stream || event.State != expected.State || string(event.Data) != string(expected.Data) || expected.Result != nil && (event.Result == nil || event.Result.Code != expected.Result.Code) {
				t.Fatalf("event=%+v expected=%+v", event, expected)
			}
		case <-time.After(time.Second):
			t.Fatal("exec event timed out")
		}
	}
	_ = remotePeer.Close()
	if code, err := connection.Wait(); err != nil || code != 7 {
		t.Fatalf("wait=%d err=%v", code, err)
	}
	_ = connection.Close()
	select {
	case <-served:
	case <-time.After(time.Second):
		t.Fatal("local exec server did not stop")
	}
}

func TestLocalExecPeerConnFailsWhenEventsCloseWithoutTerminalOutcome(t *testing.T) {
	localClient, localServer := net.Pipe()
	remoteServer, remotePeer := net.Pipe()
	remote := &blockingWaitExecRemote{
		localPeerExecRemote: &localPeerExecRemote{localPeerRemote: &localPeerRemote{Conn: remoteServer}, events: make(chan ExecEvent)},
		release:             make(chan struct{}),
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	served := make(chan error, 1)
	go func() { served <- ServeLocalPeerTerminalConn(ctx, localServer, remote, nil) }()
	connection, err := NewLocalExecPeerConn(localClient)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	defer remotePeer.Close()

	close(remote.events)
	select {
	case _, ok := <-connection.Events():
		if ok {
			t.Fatal("events remained open after remote event stream closed")
		}
	case <-time.After(time.Second):
		t.Fatal("events did not close")
	}
	waitDone := make(chan error, 1)
	go func() {
		_, waitErr := connection.Wait()
		waitDone <- waitErr
	}()
	select {
	case waitErr := <-waitDone:
		if !errors.Is(waitErr, ErrTransportLost) {
			t.Fatalf("wait error=%v, want transport loss", waitErr)
		}
	case <-time.After(time.Second):
		t.Fatal("wait blocked after remote event stream closed")
	}
	select {
	case serveErr := <-served:
		if !errors.Is(serveErr, ErrTransportLost) {
			t.Fatalf("serve error=%v, want transport loss", serveErr)
		}
	case <-time.After(time.Second):
		t.Fatal("server did not stop after remote event stream closed")
	}
}

func TestLocalExecAbortJoinsSaturatedReaderAndAllowsFreshAttachment(t *testing.T) {
	for attempt := 0; attempt < 2; attempt++ {
		client, server := net.Pipe()
		connection, err := NewLocalExecPeerConn(client)
		if err != nil {
			t.Fatal(err)
		}
		peer := connection.(*localPeerConn)
		t.Cleanup(func() { _ = peer.Abort(); _ = server.Close() })
		written := make(chan struct{})
		go func() {
			defer close(written)
			writer := &localPeerWriter{writer: server}
			payload, _ := json.Marshal(ExecEvent{OperationID: "same-operation", Stream: "stdout", Data: []byte("x")})
			for i := 0; i < 300; i++ {
				if writer.write(localPeerExecEvent, payload) != nil {
					return
				}
			}
		}()
		deadline := time.Now().Add(time.Second)
		for len(peer.events) < cap(peer.events) && time.Now().Before(deadline) {
			time.Sleep(time.Millisecond)
		}
		if len(peer.events) != cap(peer.events) {
			t.Fatal("reader did not reach real bounded event queue")
		}
		done := make(chan error, 1)
		go func() { done <- peer.Abort() }()
		select {
		case err := <-done:
			if err != nil {
				t.Fatal(err)
			}
		case <-time.After(time.Second):
			t.Fatal("abort did not join saturated reader")
		}
		select {
		case <-peer.done:
		default:
			t.Fatal("reader remains alive")
		}
		select {
		case <-written:
		case <-time.After(time.Second):
			t.Fatal("peer writer remains alive")
		}
		if err := peer.Abort(); err != nil {
			t.Fatal(err)
		}
		_ = server.Close()
	}
}

type abortExecRemote struct {
	*localPeerExecRemote
	closeCalls int
}

func (r *abortExecRemote) Close() error {
	r.mu.Lock()
	r.closeCalls++
	r.mu.Unlock()
	return r.localPeerRemote.Close()
}

func TestLocalExecAttachmentLossDetachesWithoutRemoteCancel(t *testing.T) {
	client, server := net.Pipe()
	remoteServer, remotePeer := net.Pipe()
	defer remotePeer.Close()
	remote := &abortExecRemote{localPeerExecRemote: &localPeerExecRemote{localPeerRemote: &localPeerRemote{Conn: remoteServer}, events: make(chan ExecEvent)}}
	served := make(chan error, 1)
	go func() { served <- ServeLocalPeerTerminalConn(context.Background(), server, remote, nil) }()
	connection, err := NewLocalExecPeerConn(client)
	if err != nil {
		t.Fatal(err)
	}
	if err := connection.(*localPeerConn).Abort(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-served:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(time.Second):
		t.Fatal("bridge workers did not join")
	}
	remote.mu.Lock()
	detached, canceled, closes := remote.detached, remote.cancelled, remote.closeCalls
	remote.mu.Unlock()
	if !detached || canceled || closes != 0 {
		t.Fatalf("detach=%v cancel=%v close=%d", detached, canceled, closes)
	}
	_ = remoteServer.Close()
}

type acknowledgedExecRemote struct {
	*localPeerExecRemote
	entered chan struct{}
	release chan struct{}
	failure error
}

func (r *acknowledgedExecRemote) Cancel() error {
	close(r.entered)
	<-r.release
	return r.failure
}
func TestLocalExecCancelWaitsForActualRemoteAcknowledgment(t *testing.T) {
	for _, failure := range []error{nil, io.ErrUnexpectedEOF} {
		client, server := net.Pipe()
		remoteServer, remotePeer := net.Pipe()
		remote := &acknowledgedExecRemote{localPeerExecRemote: &localPeerExecRemote{localPeerRemote: &localPeerRemote{Conn: remoteServer}, events: make(chan ExecEvent)}, entered: make(chan struct{}), release: make(chan struct{}), failure: failure}
		served := make(chan error, 1)
		go func() { served <- ServeLocalPeerTerminalConn(context.Background(), server, remote, nil) }()
		connection, err := NewLocalExecPeerConn(client)
		if err != nil {
			t.Fatal(err)
		}
		canceled := make(chan error, 1)
		go func() { canceled <- connection.Cancel() }()
		select {
		case <-remote.entered:
		case <-time.After(time.Second):
			t.Fatal("cancel did not reach remote owner")
		}
		select {
		case <-canceled:
			t.Fatal("frame write falsely confirmed remote cancellation")
		default:
		}
		close(remote.release)
		select {
		case err := <-canceled:
			if (err == nil) != (failure == nil) {
				t.Fatalf("cancel result=%v remote failure=%v", err, failure)
			}
		case <-time.After(time.Second):
			t.Fatal("cancel acknowledgment did not complete")
		}
		_ = connection.(*localPeerConn).Abort()
		select {
		case err := <-served:
			if failure != nil && !errors.Is(err, failure) {
				t.Fatal("remote original cause lost")
			}
		case <-time.After(time.Second):
			t.Fatal("bridge did not join")
		}
		_ = remoteServer.Close()
		_ = remotePeer.Close()
	}
}

// The daemon relays the target's launch notices to the CLI before terminal output.
func TestLocalPeerCarriesLaunchWarningsToTheCLI(t *testing.T) {
	localClient, localServer := net.Pipe()
	remoteServer, remotePeer := net.Pipe()
	defer remotePeer.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	cursor := &LocalPeerCursorBridge{}
	cursor.RecordLaunchWarnings([]string{"environment_pending"})
	served := make(chan error, 1)
	go func() {
		served <- ServeLocalPeerTerminalConn(ctx, localServer, &cursorPeerRemote{localPeerRemote: &localPeerRemote{Conn: remoteServer}, cursor: cursor}, cursor)
	}()
	warned := make(chan []string, 1)
	connection, err := NewLocalPeerConn(localClient, nil, nil, func(codes []string) { warned <- codes })
	if err != nil {
		t.Fatal(err)
	}
	go func() { _, _ = connection.Read(make([]byte, 1)) }()
	select {
	case codes := <-warned:
		if len(codes) != 1 || codes[0] != "environment_pending" {
			t.Fatalf("codes=%v", codes)
		}
	case <-time.After(time.Second):
		t.Fatal("launch warning did not reach the CLI")
	}
	cancel()
	_ = connection.Close()
}

type stallingPeerRemote struct {
	*localPeerRemote
	observer chan func(bool)
	done     chan struct{}
}

func (c *stallingPeerRemote) ObserveLinkState(observer func(bool)) { c.observer <- observer }
func (c *stallingPeerRemote) Wait() (int, error)                   { <-c.done; return 0, nil }

// A stalled host link shows as reconnecting in pb connect at once; the link is kept, so input typed while it is stalled
// still reaches the host exactly once, and hearing the host again shows it resumed.
func TestStalledLinkIsShownAndKeepsInput(t *testing.T) {
	localClient, localServer := net.Pipe()
	remoteServer, remotePeer := net.Pipe()
	defer remotePeer.Close()
	remote := &stallingPeerRemote{localPeerRemote: &localPeerRemote{Conn: remoteServer}, observer: make(chan func(bool), 1), done: make(chan struct{})}
	defer close(remote.done)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = ServeLocalPeerTerminalConn(ctx, localServer, remote, &LocalPeerCursorBridge{}) }()
	local, err := NewLocalPeerConn(localClient, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	events := make(chan ReconnectEvent, 8)
	conn := NewObservedReconnectingConn(ctx, local, 3, 0, func(context.Context) (Conn, error) {
		return nil, errors.New("must not redial")
	}, nil, nil, TelemetryContext{}, WithReconnectObserver(func(event ReconnectEvent) { events <- event }))
	defer conn.Close()
	report := <-remote.observer
	next := func() ReconnectEvent {
		select {
		case event := <-events:
			return event
		case <-time.After(5 * time.Second):
			t.Fatal("no event")
			return ""
		}
	}
	report(true)
	if event := next(); event != ReconnectStalled {
		t.Fatalf("event=%q, want stalled", event)
	}
	go func() { _, _ = conn.Write([]byte("keys")) }()
	buffer := make([]byte, 4)
	_ = remotePeer.SetReadDeadline(time.Now().Add(5 * time.Second))
	if _, err := io.ReadFull(remotePeer, buffer); err != nil || string(buffer) != "keys" {
		t.Fatalf("input=%q err=%v", buffer, err)
	}
	report(false)
	if event := next(); event != ReconnectResumed {
		t.Fatalf("event=%q, want resumed", event)
	}
}

// The whole way of a silent host to the person at the terminal: the daemon misses its heartbeats, tells pb over the local
// link, and pb says Reconnecting; the next heartbeat says Reconnected.
func TestSilentHostIsShownInThePbTerminal(t *testing.T) {
	previous := helperStallAfter
	helperStallAfter = 200 * time.Millisecond
	defer func() { helperStallAfter = previous }()
	host := &silentThenMessageConnection{heard: make(chan struct{})}
	helper := newHelperTerminalConn(host, &resolver.TerminalTarget{SessionID: "ses_silent"}, 1)
	go helper.readLoop()
	defer helper.finish(0, nil)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	client, daemon := net.Pipe()
	go func() {
		_ = ServeLocalPeerTerminalConn(ctx, daemon, newCursorTerminal(ctx, helper, &atomic.Int64{}, func(int) {}), &LocalPeerCursorBridge{})
	}()
	local, err := NewLocalPeerConn(client, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	events := make(chan ReconnectEvent, 8)
	conn := NewObservedReconnectingConn(ctx, local, 1, time.Minute, func(context.Context) (Conn, error) {
		return nil, errors.New("the network is still cut")
	}, nil, nil, TelemetryContext{}, WithReconnectObserver(func(event ReconnectEvent) { events <- event }))
	defer conn.Close()
	for _, want := range []ReconnectEvent{ReconnectStalled, ReconnectResumed} {
		select {
		case event := <-events:
			if event != want {
				t.Fatalf("event=%q, want %q", event, want)
			}
		case <-time.After(10 * time.Second):
			t.Fatalf("no %q shown", want)
		}
		if want == ReconnectStalled {
			host.heard <- struct{}{}
		}
	}
}

// A write the daemon IPC could not send says so (ErrInputNotSent), and marking the link lost ends it as a transport
// loss, which reconnects, instead of a clean end, which would close the terminal.
func TestLocalPeerConnFailedWriteIsNotSentAndLost(t *testing.T) {
	localClient, localServer := net.Pipe()
	conn, err := NewLocalPeerConn(localClient, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	_ = localServer.Close()
	_, writeErr := conn.Write([]byte("keys"))
	if !errors.Is(writeErr, ErrInputNotSent) {
		t.Fatalf("write err=%v, want ErrInputNotSent", writeErr)
	}
	conn.(transportFailureMarker).MarkTransportLost(writeErr)
	if _, err := conn.Wait(); !errors.Is(err, ErrTransportLost) {
		t.Fatalf("wait err=%v, want ErrTransportLost", err)
	}
}

// stoppingRemote is a peer stream whose transport dies: its output ends (EOF) and Wait fails.
type stoppingRemote struct {
	*localPeerRemote
	dead   <-chan struct{}
	closed chan struct{}
	once   sync.Once
}

func (r *stoppingRemote) Read([]byte) (int, error) { <-r.dead; return 0, io.EOF }
func (r *stoppingRemote) Wait() (int, error)       { <-r.dead; return 1, ErrTransportLost }
func (r *stoppingRemote) Close() error             { r.once.Do(func() { close(r.closed) }); return nil }

// A stopping daemon's peer streams fail before the CLI's socket closes: the failure says the daemon stopped, so the CLI
// shows Paperboat on this computer restarted, not that the machine's connection was lost. A stream that fails while the
// daemon runs is still a machine transport loss.
func TestDaemonStopReadsAsDaemonLost(t *testing.T) {
	for _, stop := range []bool{true, false} {
		localClient, localServer := net.Pipe()
		stopping, stopDaemon := context.WithCancel(context.Background())
		dead := make(chan struct{})
		go func() {
			_ = ServeLocalPeerTerminalConn(context.Background(), localServer, &stoppingRemote{localPeerRemote: &localPeerRemote{}, dead: dead, closed: make(chan struct{})}, &LocalPeerCursorBridge{Stopping: stopping})
		}()
		connection, err := NewLocalPeerConn(localClient, nil, nil)
		if err != nil {
			t.Fatal(err)
		}
		waited := make(chan error, 1)
		go func() { _, err := connection.Wait(); waited <- err }()
		time.Sleep(20 * time.Millisecond)
		if stop {
			stopDaemon()
		}
		close(dead)
		select {
		case err := <-waited:
			if errors.Is(err, ErrLocalDaemonLost) != stop || !errors.Is(err, ErrTransportLost) {
				t.Fatalf("stop=%v: read as %v", stop, err)
			}
		case <-time.After(3 * time.Second):
			t.Fatal("wait did not end")
		}
		stopDaemon()
		_ = connection.Close()
	}
}

// pb update restarts the local daemon under a running `pb exec`: the daemon ends the stream with a closed frame and
// exits, so Wait's request to it fails with a broken pipe. That is a lost link the exec reattaches from, not a failure
// of the command (macOS: update_continuity lost the running exec in 3 of 4 runs).
func TestLocalExecPeerWaitAfterTheDaemonClosedTheStreamIsATransportLoss(t *testing.T) {
	localClient, localServer := net.Pipe()
	connection, err := NewLocalExecPeerConn(localClient)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	if err := (&localPeerWriter{writer: localServer}).write(localPeerClosed, nil); err != nil {
		t.Fatal(err)
	}
	_ = localServer.Close()
	for range connection.Events() {
	}
	if _, err := connection.Wait(); !errors.Is(err, ErrTransportLost) {
		t.Fatalf("Wait after the daemon closed the stream = %v, want a transport loss", err)
	}
}

// handedOverRemote is a host link the host ended because the terminal was attached again: Read fails with the
// handover, as helperTerminalConn's does, while Wait reports it.
type handedOverRemote struct {
	*localPeerRemote
	ended <-chan struct{}
}

func (r *handedOverRemote) Read([]byte) (int, error) { <-r.ended; return 0, ErrHandedOver }
func (r *handedOverRemote) Wait() (int, error)       { <-r.ended; return 1, ErrHandedOver }
func (r *handedOverRemote) Close() error             { return nil }

// The host's handover end crosses the daemon to pb connect as a handover, not a lost link: only then does the CLI
// wait for its probe instead of redialing and taking the terminal back from it. The read failing first must not end
// the bridge before the Wait result is sent.
func TestLocalPeerCarriesAHandoverEndToTheCLI(t *testing.T) {
	localClient, localServer := net.Pipe()
	ended := make(chan struct{})
	go func() {
		_ = ServeLocalPeerTerminalConn(context.Background(), localServer, &handedOverRemote{localPeerRemote: &localPeerRemote{}, ended: ended}, &LocalPeerCursorBridge{})
	}()
	connection, err := NewLocalPeerConn(localClient, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	waited := make(chan error, 1)
	go func() { _, err := connection.Wait(); waited <- err }()
	close(ended)
	select {
	case err := <-waited:
		if !errors.Is(err, ErrHandedOver) {
			t.Fatalf("handover read as %v", err)
		}
	case <-time.After(3 * time.Second):
		t.Fatal("wait did not end")
	}
}

type noEOFRemote struct{ *localPeerRemote }

func (noEOFRemote) CloseWrite() error { return ErrInputEOFUnsupported }

// pb connect with stdin at EOF (a script, `< /dev/null`) half-closes its input. A terminal cannot take that; the daemon
// ended the link, which the CLI showed as "Paperboat on this computer restarted" and reconnected.
func TestTerminalStdinEOFKeepsTheLink(t *testing.T) {
	localClient, localServer := net.Pipe()
	remoteServer, remotePeer := net.Pipe()
	defer remotePeer.Close()
	served := make(chan error, 1)
	go func() {
		served <- ServeLocalPeerTerminalConn(context.Background(), localServer, noEOFRemote{&localPeerRemote{Conn: remoteServer}}, &LocalPeerCursorBridge{})
	}()
	connection, err := NewLocalPeerConn(localClient, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	if err := connection.(InputHalfCloser).CloseWrite(); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-served:
		t.Fatalf("daemon ended the link on stdin EOF: %v", err)
	case <-time.After(300 * time.Millisecond):
	}
	go func() { _, _ = remotePeer.Write([]byte("after")) }()
	buffer := make([]byte, 5)
	if _, err := io.ReadFull(connection, buffer); err != nil || string(buffer) != "after" {
		t.Fatalf("output after stdin EOF=%q err=%v", buffer, err)
	}
}

type recordingPeerRemote struct {
	*localPeerRemote
	observer chan func(string)
	done     chan struct{}
}

func (c *recordingPeerRemote) ObserveRecording(observer func(string)) { c.observer <- observer }
func (c *recordingPeerRemote) Wait() (int, error)                     { <-c.done; return 0, nil }

// Team recordings: the host's REC state crosses the daemon IPC to pb connect, which shows it, and every change
// arrives in order.
func TestRecordingStateReachesTheCLI(t *testing.T) {
	localClient, localServer := net.Pipe()
	remoteServer, remotePeer := net.Pipe()
	defer remotePeer.Close()
	remote := &recordingPeerRemote{localPeerRemote: &localPeerRemote{Conn: remoteServer}, observer: make(chan func(string), 1), done: make(chan struct{})}
	defer close(remote.done)
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go func() { _ = ServeLocalPeerTerminalConn(ctx, localServer, remote, &LocalPeerCursorBridge{}) }()
	local, err := NewLocalPeerConn(localClient, nil, nil)
	if err != nil {
		t.Fatal(err)
	}
	events := make(chan ReconnectEvent, 8)
	conn := NewObservedReconnectingConn(ctx, local, 3, 0, func(context.Context) (Conn, error) {
		return nil, errors.New("must not redial")
	}, nil, nil, TelemetryContext{}, WithReconnectObserver(func(event ReconnectEvent) { events <- event }))
	defer conn.Close()
	report := <-remote.observer
	for _, want := range []string{"rec_00000000-0000-4000-8000-000000000001", "", "rec_00000000-0000-4000-8000-000000000002"} {
		report(want)
		expected := ReconnectNotRecording
		if want != "" {
			expected = ReconnectRecording
		}
		select {
		case event := <-events:
			if event != expected {
				t.Fatalf("event=%q, want %q", event, expected)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no %q event", expected)
		}
		if want != "" && conn.RecordingID() != want {
			t.Fatalf("recording %q, want %q", conn.RecordingID(), want)
		}
	}
}

func TestRecordingStateTellsALateObserverAndOnlyChanges(t *testing.T) {
	var state recordingState
	var seen []string
	state.report("rec_a")
	state.observe(func(id string) { seen = append(seen, id) })
	state.report("rec_a")
	state.report("")
	if len(seen) != 2 || seen[0] != "rec_a" || seen[1] != "" {
		t.Fatalf("seen=%v", seen)
	}
}

type failingReadConn struct {
	net.Conn
	err error
}

func (c failingReadConn) Read([]byte) (int, error) { return 0, c.err }

// A daemon link that fails to read ends the exec as a lost transport whatever errno the platform gives (Windows names
// a closed pipe several ways): the exec recovery decides on the cause tree, and an errno it does not know must not
// veto resuming a started operation (TestExecRecoveryKeepsItsBudgetAfterTransientReplacementHandshake failed on it).
func TestLocalPeerReadFailureIsALostTransportWhateverTheErrno(t *testing.T) {
	unknown := syscall.Errno(4242)
	local, peer := net.Pipe()
	defer peer.Close()
	go func() { _, _ = io.Copy(io.Discard, peer) }() // the daemon end takes what the client writes
	connection, err := NewLocalExecPeerConn(failingReadConn{Conn: local, err: &net.OpError{Op: "read", Net: "pipe", Err: unknown}})
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	_, waitErr := connection.Wait()
	if !errors.Is(waitErr, ErrTransportLost) || !errors.Is(waitErr, ErrLocalDaemonLost) {
		t.Fatalf("Wait = %v, want a lost local daemon", waitErr)
	}
	if errors.Is(waitErr, unknown) {
		t.Fatalf("the unrecognised errno stayed in the cause tree: %v", waitErr)
	}
}

type failingWriteConn struct {
	net.Conn
	err error
}

func (c failingWriteConn) Write([]byte) (int, error) { return 0, c.err }

// Input written to a daemon link that has gone is a lost transport whatever errno the platform gives, like a failed
// read: the exec recovery refuses to resume over an errno it does not know (TestExecRecoveryKeepsItsBudgetAfterTransientReplacementHandshake
// failed on Windows when the daemon closed the link before the end-of-input frame was written).
func TestLocalPeerWriteFailureIsALostTransportWhateverTheErrno(t *testing.T) {
	unknown := syscall.Errno(4242)
	local, peer := net.Pipe()
	defer peer.Close()
	go func() { _, _ = io.Copy(io.Discard, peer) }()
	connection, err := NewLocalExecPeerConn(failingWriteConn{Conn: local, err: &net.OpError{Op: "write", Net: "pipe", Err: unknown}})
	if err != nil {
		t.Fatal(err)
	}
	defer connection.Close()
	_, writeErr := connection.Write([]byte("in"))
	closeErr := connection.(InputHalfCloser).CloseWrite()
	for name, got := range map[string]error{"Write": writeErr, "CloseWrite": closeErr} {
		if !errors.Is(got, ErrLocalDaemonLost) || !errors.Is(got, ErrTransportLost) || errors.Is(got, unknown) {
			t.Fatalf("%s = %v, want a lost local daemon without the errno in the cause tree", name, got)
		}
	}
}

// A refused read ended the window's output for good while its input kept working: the link is lost and the window reattaches.
func TestReconnectingConnReplacesALinkWhoseReadFails(t *testing.T) {
	open := func(sequence uint64, text string) Conn {
		client, daemon := net.Pipe()
		t.Cleanup(func() { _ = client.Close(); _ = daemon.Close() })
		go func() { _, _ = io.Copy(io.Discard, daemon) }()
		go func() {
			writer := &localPeerWriter{writer: daemon}
			for _, at := range []uint64{10, sequence} {
				payload := binary.BigEndian.AppendUint64(nil, at)
				if writer.write(localPeerTerminalData, append(payload, text...)) != nil {
					return
				}
			}
		}()
		connection, err := NewLocalPeerConn(client, func(int) {}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return connection
	}
	connection := NewObservedReconnectingConn(context.Background(), open(5, "old"), 1, time.Millisecond,
		func(context.Context) (Conn, error) { return open(11, "new"), nil }, nil, nil, TelemetryContext{})
	defer func() { // the supervisor has ended when the test does: a later test's write to reattachRefillAfter is ordered after its read
		_ = connection.Close()
		connection.Wait()
	}()
	got := make(chan struct{})
	go func() {
		var output []byte
		buffer := make([]byte, 64)
		for {
			n, err := connection.Read(buffer)
			if output = append(output, buffer[:n]...); bytes.Contains(output, []byte("new")) {
				close(got)
				return
			}
			if err != nil {
				return
			}
		}
	}()
	select {
	case <-got:
	case <-time.After(5 * time.Second):
		t.Fatal("no output after the read was refused")
	}
}
