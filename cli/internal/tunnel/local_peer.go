package tunnel

import (
	"context"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"sync"
	"sync/atomic"
	"syscall"
	"time"

	"github.com/pinksaucepasta/paperboat/shared/reporting"
	"github.com/pinksaucepasta/paperboat/shared/safego"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

const localPeerMaximumFrame = 1 << 20

const (
	localPeerData byte = iota + 1
	localPeerResize
	localPeerCloseWrite
	localPeerWait
	localPeerClose
	localPeerResult
	localPeerFailure
	localPeerExecEvent
	localPeerExecCancel
	localPeerExecSignal
	localPeerExecDetach
	localPeerClosed
	localPeerMetadata
	localPeerTerminalData
	localPeerTerminalSequence
	localPeerReplayGap
	localPeerExecCancelAck
	localPeerLaunchWarning
	localPeerLinkState
	localPeerRecording
	localPeerTerminalAck
)

// A localPeerFailure payload says why the terminal link failed; empty is a lost transport.
const (
	localPeerFailureDaemonStopping byte = 1
	localPeerFailureHandedOver     byte = 2
)

// LinkStateObserver is a terminal connection that reports when its host goes silent (true) and is heard again (false).
type LinkStateObserver interface{ ObserveLinkState(func(stalled bool)) }

type localPeerReplayGapPayload struct{ requested, earliest, latest uint64 }

// LocalPeerCursorBridge carries terminal output ordering across the daemon IPC
// boundary. A sequence recorded while Read is active belongs to that returned
// data; a sequence recorded outside Read is an attachment baseline.
type LocalPeerCursorBridge struct {
	mu       sync.Mutex
	inRead   bool
	baseline uint64
	read     uint64
	gaps     []localPeerReplayGapPayload
	warnings []string
	// Stopping ends when this daemon starts to stop: a stream that fails after it tells the CLI the daemon restarted.
	Stopping context.Context
}

func (b *LocalPeerCursorBridge) stopping() bool {
	return b != nil && b.Stopping != nil && b.Stopping.Err() != nil
}

func (b *LocalPeerCursorBridge) RecordSequence(sequence int) {
	if b == nil || sequence < 0 {
		return
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.inRead {
		b.read = max(b.read, uint64(sequence))
	} else {
		b.baseline = max(b.baseline, uint64(sequence))
	}
}
func (b *LocalPeerCursorBridge) RecordReplayGap(requested, earliest, latest uint64) {
	if b == nil {
		return
	}
	b.mu.Lock()
	if len(b.gaps) < 4 {
		b.gaps = append(b.gaps, localPeerReplayGapPayload{requested, earliest, latest})
	}
	b.mu.Unlock()
}

// RecordLaunchWarnings keeps the target's launch notices for the CLI.
func (b *LocalPeerCursorBridge) RecordLaunchWarnings(codes []string) {
	if b == nil || len(codes) == 0 {
		return
	}
	b.mu.Lock()
	b.warnings = append(b.warnings[:0], codes...)
	b.mu.Unlock()
}
func (b *LocalPeerCursorBridge) takeLaunchWarnings() []string {
	if b == nil {
		return nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	warnings := b.warnings
	b.warnings = nil
	return warnings
}
func (b *LocalPeerCursorBridge) beginRead() {
	if b != nil {
		b.mu.Lock()
		b.inRead = true
		b.read = 0
		b.mu.Unlock()
	}
}
func (b *LocalPeerCursorBridge) endRead() uint64 {
	if b == nil {
		return 0
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	b.inRead = false
	return b.read
}
func (b *LocalPeerCursorBridge) takeBaselineAndGaps() (uint64, []localPeerReplayGapPayload) {
	if b == nil {
		return 0, nil
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	sequence := b.baseline
	b.baseline = 0
	gaps := append([]localPeerReplayGapPayload(nil), b.gaps...)
	b.gaps = nil
	return sequence, gaps
}

type localPeerMetadataPayload struct {
	RuntimeVersion string `json:"runtime_version,omitempty"`
}

// A client of the local stream tells the daemon how many output bytes it has taken (localPeerTerminalAck, a running total),
// and the daemon keeps at most localPeerWindowBytes ahead of that. Without it the stream, the pipe or socket buffers and the
// client's queue hold output the Ctrl-C cut cannot reach, and a slow console (a Windows ConPTY, 160 KB/s) paints it for
// seconds after the key (X-24); what stays behind the window is cut by the host. Prior art: ttyd pauses the PTY while its
// websocket send buffer is full, tmux stops reading a pane while the client's backlog is large.
const (
	localPeerWindowBytes  = 32 << 10
	localPeerAckStepBytes = 8 << 10
)

type localPeerPacer struct {
	sent, acked atomic.Uint64
	wake        chan struct{}
}

func newLocalPeerPacer() *localPeerPacer { return &localPeerPacer{wake: make(chan struct{}, 1)} }

func (p *localPeerPacer) ack(total uint64) {
	for {
		current := p.acked.Load()
		if total <= current || p.acked.CompareAndSwap(current, total) {
			break
		}
	}
	select {
	case p.wake <- struct{}{}:
	default:
	}
}

// wait blocks while the client has more than the window to take; false means the bridge is done.
func (p *localPeerPacer) wait(stop <-chan struct{}) bool {
	for p.sent.Load()-min(p.acked.Load(), p.sent.Load()) >= localPeerWindowBytes {
		select {
		case <-p.wake:
		case <-stop:
			return false
		}
	}
	return true
}

type localPeerWriter struct {
	writer io.Writer
	mu     sync.Mutex
}

func (w *localPeerWriter) write(kind byte, payload []byte) error {
	if w == nil || w.writer == nil || len(payload) > localPeerMaximumFrame {
		return ErrPeerTerminalInvalid
	}
	header := [5]byte{kind}
	binary.BigEndian.PutUint32(header[1:], uint32(len(payload)))
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := writeNativeFull(w.writer, header[:]); err != nil {
		return err
	}
	return writeNativeFull(w.writer, payload)
}

func readLocalPeerFrame(reader io.Reader) (byte, []byte, error) {
	var header [5]byte
	if _, err := io.ReadFull(reader, header[:]); err != nil {
		return 0, nil, err
	}
	size := binary.BigEndian.Uint32(header[1:])
	if size > localPeerMaximumFrame || header[0] < localPeerData || header[0] > localPeerTerminalAck {
		return 0, nil, ErrPeerTerminalInvalid
	}
	payload := make([]byte, size)
	if _, err := io.ReadFull(reader, payload); err != nil {
		return 0, nil, err
	}
	return header[0], payload, nil
}

// ServeLocalPeerConn projects the terminal connection contract over one
// authenticated local Unix stream. The remote carrier remains daemon-owned.
func ServeLocalPeerConn(ctx context.Context, local net.Conn, remote Conn) error {
	return serveLocalPeerConn(ctx, local, remote, false, nil)
}

func ServeLocalPeerTerminalConn(ctx context.Context, local net.Conn, remote Conn, cursor *LocalPeerCursorBridge) error {
	return serveLocalPeerConn(ctx, local, remote, false, cursor)
}

// ServeLocalPeerDebugConn includes one negotiated metadata frame before the
// terminal byte stream. Normal terminal and exec streams remain unchanged.
func ServeLocalPeerDebugConn(ctx context.Context, local net.Conn, remote Conn) error {
	return serveLocalPeerConn(ctx, local, remote, true, nil)
}

func ServeLocalPeerDebugTerminalConn(ctx context.Context, local net.Conn, remote Conn, cursor *LocalPeerCursorBridge) error {
	return serveLocalPeerConn(ctx, local, remote, true, cursor)
}

func serveLocalPeerConn(ctx context.Context, local net.Conn, remote Conn, includeMetadata bool, cursor *LocalPeerCursorBridge) (returnErr error) {
	if ctx == nil || local == nil || remote == nil {
		return ErrPeerTerminalInvalid
	}
	remoteExec, isExec := remote.(ExecConn)
	stop := make(chan struct{})
	var workers sync.WaitGroup
	defer func() {
		close(stop)
		// Losing an attachment must not terminate its durable remote operation.
		if isExec {
			returnErr = errors.Join(returnErr, remoteExec.Detach())
		} else {
			returnErr = errors.Join(returnErr, remote.Close())
		}
		returnErr = errors.Join(returnErr, local.Close())
		if isExec {
			workers.Wait()
		}
	}()
	writer := &localPeerWriter{writer: local}
	if includeMetadata {
		metadata, err := json.Marshal(localPeerMetadataPayload{RuntimeVersion: TerminalRuntimeVersion(remote)})
		if err != nil || len(metadata) > localPeerMaximumFrame {
			return ErrPeerTerminalInvalid
		}
		if err := writer.write(localPeerMetadata, metadata); err != nil {
			return err
		}
	}
	done := make(chan error, 3)
	pacer := newLocalPeerPacer()
	outputDone := make(chan struct{})
	waitStarted := false
	if observed, ok := remote.(LinkStateObserver); ok && !isExec {
		observed.ObserveLinkState(func(stalled bool) {
			state := byte(0)
			if stalled {
				state = 1
			}
			_ = writer.write(localPeerLinkState, []byte{state})
		})
	}
	if observed, ok := remote.(RecordingObserver); ok && !isExec {
		observed.ObserveRecording(func(recording bool) {
			state := byte(0)
			if recording {
				state = 1
			}
			_ = writer.write(localPeerRecording, []byte{state})
		})
	}
	if isExec {
		workers.Add(1)
		go func() {
			defer safego.Report()
			defer workers.Done()
			defer close(outputDone)
			terminal := false
			for {
				var event ExecEvent
				var ok bool
				select {
				case event, ok = <-remoteExec.Events():
				case <-stop:
					return
				}
				if !ok {
					break
				}
				if event.Stream == "" && event.State != "" && event.State != "started" {
					terminal = true
				}
				encoded, err := json.Marshal(event)
				if err != nil || len(encoded) > localPeerMaximumFrame {
					done <- ErrPeerTerminalInvalid
					return
				}
				if err := writer.write(localPeerExecEvent, encoded); err != nil {
					done <- err
					return
				}
				if terminal {
					return
				}
			}
			// An exec event stream can close normally only after its terminal
			// event. Without one, the remote operation outcome is unknown and
			// Wait may never unblock after a carrier or host failure.
			if !terminal {
				done <- ErrTransportLost
			}
		}()
	} else {
		go func() {
			defer safego.Report()
			defer close(outputDone)
			sequence, gaps := cursor.takeBaselineAndGaps()
			if warnings := cursor.takeLaunchWarnings(); len(warnings) > 0 {
				if encoded, err := json.Marshal(warnings); err == nil && len(encoded) <= localPeerMaximumFrame {
					if err := writer.write(localPeerLaunchWarning, encoded); err != nil {
						done <- err
						return
					}
				}
			}
			for _, gap := range gaps {
				payload := make([]byte, 24)
				binary.BigEndian.PutUint64(payload, gap.requested)
				binary.BigEndian.PutUint64(payload[8:], gap.earliest)
				binary.BigEndian.PutUint64(payload[16:], gap.latest)
				if err := writer.write(localPeerReplayGap, payload); err != nil {
					done <- err
					return
				}
			}
			if sequence > 0 {
				payload := make([]byte, 8)
				binary.BigEndian.PutUint64(payload, sequence)
				if err := writer.write(localPeerTerminalSequence, payload); err != nil {
					done <- err
					return
				}
			}
			buffer := make([]byte, 32<<10)
			for {
				if !pacer.wait(stop) {
					return
				}
				cursor.beginRead()
				count, err := remote.Read(buffer)
				sequence := cursor.endRead()
				if count > 0 {
					payload := make([]byte, 8+count)
					binary.BigEndian.PutUint64(payload, sequence)
					copy(payload[8:], buffer[:count])
					if writeErr := writer.write(localPeerTerminalData, payload); writeErr != nil {
						done <- writeErr
						return
					}
					pacer.sent.Add(uint64(count))
				}
				if err != nil {
					if count == 0 && sequence > 0 {
						payload := make([]byte, 8)
						binary.BigEndian.PutUint64(payload, sequence)
						if writeErr := writer.write(localPeerTerminalSequence, payload); writeErr != nil {
							done <- writeErr
							return
						}
					}
					// A handover is reported by the Wait result; ending the bridge here could close it before that is sent.
					if !errors.Is(err, io.EOF) && !errors.Is(err, io.ErrClosedPipe) && !errors.Is(err, net.ErrClosed) && !errors.Is(err, ErrHandedOver) {
						done <- err
					}
					return
				}
			}
		}()
	}
	// Acknowledgements are taken here, ahead of the frames below: handling a key can wait for output to be read (the Ctrl-C
	// hold), and output is read only as acknowledgements arrive.
	type localPeerFrame struct {
		kind    byte
		payload []byte
		err     error
	}
	frames := make(chan localPeerFrame, 256)
	go func() {
		defer safego.Report()
		for {
			kind, payload, err := readLocalPeerFrame(local)
			if err == nil && kind == localPeerTerminalAck {
				if isExec || len(payload) != 8 {
					err = ErrPeerTerminalInvalid
				} else {
					pacer.ack(binary.BigEndian.Uint64(payload))
					continue
				}
			}
			select {
			case frames <- localPeerFrame{kind, payload, err}:
			case <-stop:
				return
			}
			if err != nil {
				return
			}
		}
	}()
	workers.Add(1)
	go func() {
		defer safego.Report()
		defer workers.Done()
		for {
			var frame localPeerFrame
			select {
			case frame = <-frames:
			case <-stop:
				return
			}
			kind, payload, err := frame.kind, frame.payload, frame.err
			if err != nil {
				done <- err
				return
			}
			switch kind {
			case localPeerData:
				if _, err := remote.Write(payload); err != nil {
					done <- err
					return
				}
			case localPeerResize:
				if len(payload) != 4 {
					done <- ErrPeerTerminalInvalid
					return
				}
				rows, cols := binary.BigEndian.Uint16(payload[:2]), binary.BigEndian.Uint16(payload[2:])
				if resizeErr := remote.Resize(rows, cols); resizeErr != nil {
					done <- resizeErr
					return
				}
			case localPeerCloseWrite:
				// A terminal has no stdin EOF: the client already ignores that, so the link stays up (ending it read as a
				// daemon restart, and a remote Wait cut short by the close could even report exit 0).
				if closer, ok := remote.(InputHalfCloser); ok {
					if err := closer.CloseWrite(); err != nil && !errors.Is(err, ErrInputEOFUnsupported) {
						done <- err
						return
					}
				}
			case localPeerWait:
				if waitStarted {
					done <- ErrPeerTerminalInvalid
					return
				}
				waitStarted = true
				workers.Add(1)
				go func() {
					defer workers.Done()
					code, waitErr := remote.Wait()
					<-outputDone
					result := make([]byte, 4)
					binary.BigEndian.PutUint32(result, uint32(int32(code)))
					kind := localPeerResult
					if waitErr != nil {
						kind, result = localPeerFailure, nil
						if errors.Is(waitErr, ErrHandedOver) {
							result = []byte{localPeerFailureHandedOver}
						} else if cursor.stopping() {
							result = []byte{localPeerFailureDaemonStopping}
						}
					}
					if err := writer.write(kind, result); err != nil {
						done <- err
					}
				}()
			case localPeerClose:
				closeErr := remote.Close()
				ackErr := writer.write(localPeerClosed, nil)
				done <- errors.Join(closeErr, ackErr)
				return
			case localPeerExecCancel:
				if !isExec {
					done <- ErrPeerTerminalInvalid
					return
				}
				if err := remoteExec.Cancel(); err != nil {
					done <- err
					return
				}
				if err := writer.write(localPeerExecCancelAck, nil); err != nil {
					done <- err
					return
				}
			case localPeerExecSignal:
				if !isExec || len(payload) == 0 || len(payload) > 64 {
					done <- ErrPeerTerminalInvalid
					return
				}
				if err := remoteExec.Signal(string(payload)); err != nil {
					done <- err
					return
				}
			case localPeerExecDetach:
				if !isExec {
					done <- ErrPeerTerminalInvalid
					return
				}
				if err := remoteExec.Detach(); err != nil {
					done <- err
					return
				}
			default:
				done <- ErrPeerTerminalInvalid
				return
			}
		}
	}()
	select {
	case err := <-done:
		if PeerDisconnected(err) {
			return nil
		}
		return err
	case <-ctx.Done():
		return ctx.Err()
	}
}

// PeerDisconnected reports whether err only says the other end of a local connection is gone: a
// client that leaves after its result (or while a final frame is being written) is not a failure.
// net.Pipe reports that as io.ErrClosedPipe, sockets as EPIPE or ECONNRESET.
func PeerDisconnected(err error) bool {
	return errors.Is(err, io.EOF) || errors.Is(err, net.ErrClosed) || errors.Is(err, io.ErrClosedPipe) ||
		errors.Is(err, syscall.EPIPE) || errors.Is(err, syscall.ECONNRESET)
}

type localPeerConn struct {
	connection        net.Conn
	writer            *localPeerWriter
	runtimeVersion    string
	initialKind       byte
	initialPayload    []byte
	data              chan localPeerOutput
	result            chan localPeerWaitResult
	done              chan struct{}
	closed            chan struct{}
	cancelAck         chan struct{}
	cancelOnce        sync.Once
	stop              chan struct{}
	events            chan ExecEvent
	exec              bool
	mu                sync.Mutex
	pending           []byte
	pendingSequence   uint64
	taken, ackedTaken uint64 // output bytes handed to Read, and the total the daemon was last told
	committedSequence uint64
	sequenceSink      func(int)
	delivered         func() int // see SkipDelivered
	skipThrough       uint64
	seenSequence      uint64 // where the last frame this link read ended: the byte cursor the next frame should continue
	replayGapSink     func(uint64, uint64, uint64)
	launchWarningSink func([]string)
	linkMu            sync.Mutex
	linkStalled       bool
	linkObserver      func(stalled bool)
	recordingState    recordingState
	once              sync.Once
	stopOnce          sync.Once
	closeErr          error
}

type localPeerOutput struct {
	data     []byte
	sequence uint64
}

type localPeerWaitResult struct {
	code int
	err  error
}

func NewLocalPeerConn(connection net.Conn, sequenceSink func(int), replayGapSink func(uint64, uint64, uint64), launchWarningSink ...func([]string)) (Conn, error) {
	value, err := newLocalPeerConn(connection, false, false, sequenceSink, replayGapSink, launchWarningSink...)
	if err != nil {
		return nil, err
	}
	return &localBasicPeerConn{inner: value.(*localPeerConn)}, nil
}

func newLocalPeerDebugConn(connection net.Conn, sequenceSink func(int), replayGapSink func(uint64, uint64, uint64), launchWarningSink ...func([]string)) (Conn, error) {
	value, err := newLocalPeerConn(connection, false, true, sequenceSink, replayGapSink, launchWarningSink...)
	if err != nil {
		return nil, err
	}
	return &localBasicPeerConn{inner: value.(*localPeerConn)}, nil
}

type localBasicPeerConn struct{ inner *localPeerConn }

func (c *localBasicPeerConn) Read(v []byte) (int, error)     { return c.inner.Read(v) }
func (c *localBasicPeerConn) Write(v []byte) (int, error)    { return c.inner.Write(v) }
func (c *localBasicPeerConn) Close() error                   { return c.inner.Close() }
func (c *localBasicPeerConn) Resize(rows, cols uint16) error { return c.inner.Resize(rows, cols) }
func (c *localBasicPeerConn) Wait() (int, error)             { return c.inner.Wait() }
func (c *localBasicPeerConn) SkipDelivered(delivered func() int) {
	c.inner.SkipDelivered(delivered)
}
func (c *localBasicPeerConn) CloseWrite() error { return c.inner.CloseWrite() }

func NewLocalExecPeerConn(connection net.Conn) (ExecConn, error) {
	value, err := newLocalPeerConn(connection, true, false, nil, nil)
	if err != nil {
		return nil, err
	}
	return value.(*localPeerConn), nil
}

func newLocalPeerConn(connection net.Conn, exec, expectMetadata bool, sequenceSink func(int), replayGapSink func(uint64, uint64, uint64), launchWarningSink ...func([]string)) (Conn, error) {
	if connection == nil {
		return nil, ErrPeerTerminalInvalid
	}
	value := &localPeerConn{connection: connection, writer: &localPeerWriter{writer: connection}, data: make(chan localPeerOutput, 8), result: make(chan localPeerWaitResult, 1), done: make(chan struct{}), closed: make(chan struct{}), cancelAck: make(chan struct{}), stop: make(chan struct{}), events: make(chan ExecEvent, 256), exec: exec, sequenceSink: sequenceSink, replayGapSink: replayGapSink}
	if len(launchWarningSink) > 0 {
		value.launchWarningSink = launchWarningSink[0]
	}
	if expectMetadata {
		_ = connection.SetReadDeadline(time.Now().Add(time.Second))
		kind, payload, err := readLocalPeerFrame(connection)
		_ = connection.SetReadDeadline(time.Time{})
		if err != nil {
			var networkError net.Error
			if !errors.As(err, &networkError) || !networkError.Timeout() {
				return nil, err
			}
		} else if kind == localPeerMetadata {
			var metadata localPeerMetadataPayload
			if json.Unmarshal(payload, &metadata) != nil {
				return nil, ErrPeerTerminalInvalid
			}
			value.runtimeVersion = metadata.RuntimeVersion
		} else {
			value.initialKind, value.initialPayload = kind, payload
		}
	}
	go value.readLoop()
	return value, nil
}

// ObserveLinkState also tells a late observer that the link is stalled already.
func (c *localPeerConn) ObserveLinkState(observer func(stalled bool)) {
	c.linkMu.Lock()
	defer c.linkMu.Unlock()
	c.linkObserver = observer
	if c.linkStalled {
		observer(true)
	}
}

func (c *localBasicPeerConn) ObserveLinkState(observer func(stalled bool)) {
	c.inner.ObserveLinkState(observer)
}

func (c *localPeerConn) ObserveRecording(observer func(recording bool)) {
	c.recordingState.observe(observer)
}

func (c *localBasicPeerConn) ObserveRecording(observer func(recording bool)) {
	c.inner.ObserveRecording(observer)
}

func (c *localBasicPeerConn) MarkTransportLost(err error) { c.inner.MarkTransportLost(err) }

func (c *localBasicPeerConn) TerminalRuntimeVersion() string { return c.inner.runtimeVersion }

// localDaemonLost reports a failed read or write on the daemon link as a lost local daemon. A plain end of the stream
// stays in the cause tree; any other error is kept as text only, because the link is gone whatever the platform calls
// it (Windows names a closed pipe by several errnos) and a caller that decides on the cause tree must not refuse to
// resume a started operation over an errno it does not know.
func localDaemonLost(err error) error {
	if errors.Is(err, io.EOF) || errors.Is(err, io.ErrUnexpectedEOF) || errors.Is(err, io.ErrClosedPipe) || errors.Is(err, net.ErrClosed) {
		return errors.Join(ErrLocalDaemonLost, err)
	}
	return reporting.WithHiddenCause(fmt.Errorf("%w: %v", ErrLocalDaemonLost, err), err)
}

func (c *localPeerConn) readLoop() {
	defer safego.Report()
	defer close(c.done)
	defer close(c.data)
	defer close(c.events)
	for {
		kind, payload, err := c.initialKind, c.initialPayload, error(nil)
		c.initialKind, c.initialPayload = 0, nil
		if kind == 0 {
			kind, payload, err = readLocalPeerFrame(c.connection)
		}
		if err != nil {
			if !errors.Is(err, ErrPeerTerminalInvalid) {
				err = localDaemonLost(err)
			}
			select {
			case c.result <- localPeerWaitResult{err: err}:
			default:
			}
			return
		}
		switch kind {
		case localPeerTerminalData:
			if c.exec || len(payload) < 8 {
				c.publishResult(localPeerWaitResult{err: ErrPeerTerminalInvalid})
				return
			}
			if !c.enqueue(localPeerOutput{data: payload[8:], sequence: binary.BigEndian.Uint64(payload)}) {
				return
			}
		case localPeerTerminalSequence:
			if c.exec || len(payload) != 8 {
				c.publishResult(localPeerWaitResult{err: ErrPeerTerminalInvalid})
				return
			}
			if !c.enqueue(localPeerOutput{sequence: binary.BigEndian.Uint64(payload)}) {
				return
			}
		case localPeerRecording:
			if c.exec || len(payload) != 1 {
				c.publishResult(localPeerWaitResult{err: ErrPeerTerminalInvalid})
				return
			}
			c.recordingState.report(payload[0] == 1)
		case localPeerLinkState:
			if c.exec || len(payload) != 1 {
				c.publishResult(localPeerWaitResult{err: ErrPeerTerminalInvalid})
				return
			}
			c.linkMu.Lock()
			c.linkStalled = payload[0] == 1
			if c.linkObserver != nil {
				c.linkObserver(c.linkStalled)
			}
			c.linkMu.Unlock()
		case localPeerLaunchWarning:
			var codes []string
			if c.exec || json.Unmarshal(payload, &codes) != nil || len(codes) > 8 {
				c.publishResult(localPeerWaitResult{err: ErrPeerTerminalInvalid})
				return
			}
			if c.launchWarningSink != nil {
				c.launchWarningSink(codes)
			}
		case localPeerReplayGap:
			if c.exec || len(payload) != 24 {
				c.publishResult(localPeerWaitResult{err: ErrPeerTerminalInvalid})
				return
			}
			requested, earliest, latest := binary.BigEndian.Uint64(payload), binary.BigEndian.Uint64(payload[8:]), binary.BigEndian.Uint64(payload[16:])
			if earliest > latest {
				c.publishResult(localPeerWaitResult{err: ErrPeerTerminalInvalid})
				return
			}
			if c.replayGapSink != nil {
				c.replayGapSink(requested, earliest, latest)
			}
		case localPeerResult:
			if len(payload) != 4 {
				c.publishResult(localPeerWaitResult{err: ErrPeerTerminalInvalid})
				return
			}
			c.publishResult(localPeerWaitResult{code: int(int32(binary.BigEndian.Uint32(payload)))})
		case localPeerFailure:
			switch {
			case len(payload) == 1 && payload[0] == localPeerFailureDaemonStopping:
				c.publishResult(localPeerWaitResult{err: ErrLocalDaemonLost})
			case len(payload) == 1 && payload[0] == localPeerFailureHandedOver:
				c.publishResult(localPeerWaitResult{err: ErrHandedOver})
			default:
				c.publishResult(localPeerWaitResult{err: ErrTransportLost})
			}
		case localPeerExecEvent:
			if !c.exec {
				c.publishResult(localPeerWaitResult{err: ErrPeerTerminalInvalid})
				return
			}
			var event ExecEvent
			if json.Unmarshal(payload, &event) != nil || event.OperationID == "" {
				c.publishResult(localPeerWaitResult{err: ErrPeerTerminalInvalid})
				return
			}
			select {
			case c.events <- event:
			case <-c.stop:
				return
			}
			if event.Stream == "" && event.State != "" && event.State != "started" {
				result := localPeerWaitResult{}
				if event.Result != nil {
					result.code = terminalprotocol.ExitCode(event.Result.Code, event.Result.Signal)
				}
				if event.State == "failed" || event.State == "canceled" {
					result.err = &RemoteExecError{Code: firstNonEmptyExec(event.ErrorCode, event.State)}
				}
				select {
				case c.result <- result:
				default:
				}
			}
		case localPeerExecCancelAck:
			if !c.exec || len(payload) != 0 {
				c.publishResult(localPeerWaitResult{err: ErrPeerTerminalInvalid})
				return
			}
			c.cancelOnce.Do(func() { close(c.cancelAck) })
		case localPeerClosed:
			close(c.closed)
			return
		default:
			c.publishResult(localPeerWaitResult{err: ErrPeerTerminalInvalid})
			return
		}
	}
}

func (c *localPeerConn) publishResult(result localPeerWaitResult) {
	select {
	case c.result <- result:
	default:
	}
}

// Abort releases only the local attachment. It never sends remote cancel.
// Closing the owned carrier interrupts pending writes and joins its reader.
func (c *localPeerConn) Abort() error {
	c.once.Do(func() {
		c.stopOnce.Do(func() { close(c.stop) })
		c.closeErr = c.connection.Close()
		<-c.done
	})
	return c.closeErr
}

func (c *localPeerConn) enqueue(output localPeerOutput) bool {
	select {
	case c.data <- output:
		return true
	case <-c.stop:
		return false
	}
}

func (c *localPeerConn) commitSequence(sequence uint64) error {
	if sequence == 0 {
		return nil
	}
	if sequence < c.committedSequence || sequence > uint64(^uint(0)>>1) {
		return ErrPeerTerminalInvalid
	}
	if sequence == c.committedSequence {
		return nil
	}
	c.committedSequence = sequence
	if c.sequenceSink != nil {
		c.sequenceSink(int(sequence))
	}
	return nil
}

func (c *localPeerConn) Read(value []byte) (int, error) {
	if len(value) == 0 {
		return 0, nil
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.pending) > 0 {
		count := copy(value, c.pending)
		c.pending = c.pending[count:]
		if len(c.pending) == 0 && c.pendingSequence > 0 {
			if err := c.commitSequence(c.pendingSequence); err != nil {
				c.pendingSequence = 0
				return 0, err
			}
			c.pendingSequence = 0
		}
		c.ackTaken(count)
		return count, nil
	}
	if c.delivered != nil {
		c.skipThrough, c.delivered = uint64(max(c.delivered(), 0)), nil
	}
	var output localPeerOutput
	for {
		var ok bool
		output, ok = <-c.data
		if !ok {
			return 0, io.EOF
		}
		continues := output.sequence != 0 && output.sequence >= uint64(len(output.data)) && output.sequence-uint64(len(output.data)) == c.seenSequence
		if output.sequence != 0 {
			c.seenSequence = output.sequence
		}
		if output.sequence != 0 && output.sequence <= c.skipThrough {
			continue // replayed output another link already delivered
		}
		if start := output.sequence - uint64(len(output.data)); continues && len(output.data) > 0 && start < c.skipThrough {
			// The replay arrives as one frame that starts before what the other link delivered: keep the rest. A frame
			// that does not continue this link's cursor (a screen checkpoint) is not a byte range and is never cut.
			output.data = output.data[c.skipThrough-start:]
		}
		if len(output.data) > 0 {
			break
		}
		if err := c.commitSequence(output.sequence); err != nil {
			return 0, err
		}
	}
	count := copy(value, output.data)
	if count < len(output.data) {
		c.pending = append(c.pending, output.data[count:]...)
		c.pendingSequence = output.sequence
	} else if err := c.commitSequence(output.sequence); err != nil {
		return 0, err
	}
	c.ackTaken(count)
	return count, nil
}

// ackTaken tells the daemon (localPeerTerminalAck) how much output Read has handed out, every localPeerAckStepBytes. A failed
// write is the lost link, which the read loop reports.
func (c *localPeerConn) ackTaken(count int) {
	c.taken += uint64(count)
	if c.exec || c.taken-c.ackedTaken < localPeerAckStepBytes {
		return
	}
	var total [8]byte
	binary.BigEndian.PutUint64(total[:], c.taken)
	if c.writer.write(localPeerTerminalAck, total[:]) == nil {
		c.ackedTaken = c.taken
	}
}

// Write sends one data frame; the daemon acts only on whole frames, so a failed write sent nothing.
func (c *localPeerConn) Write(value []byte) (int, error) {
	if err := c.writer.write(localPeerData, value); err != nil {
		return 0, errors.Join(ErrInputNotSent, localDaemonLost(err))
	}
	return len(value), nil
}

// SkipDelivered makes this link, once adopted, drop replayed output up to the sequence the terminal had
// delivered when the first Read arrives. A probe link attaches from the cursor of its dial; the stalled link it
// replaces can still deliver output while the probe attaches (the network returning), and that output came back
// as duplicate lines (F3-15 N4, 1-3 lines). The carrier-move path trims the same way (helperTerminalConn.skipThrough).
func (c *localPeerConn) SkipDelivered(delivered func() int) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.delivered = delivered
}

// MarkTransportLost ends the link as a transport loss, so the terminal reconnects instead of ending.
func (c *localPeerConn) MarkTransportLost(err error) {
	c.publishResult(localPeerWaitResult{code: 1, err: errors.Join(ErrTransportLost, err)})
	_ = c.Abort()
}
func (c *localPeerConn) Resize(rows, cols uint16) error {
	payload := make([]byte, 4)
	binary.BigEndian.PutUint16(payload, rows)
	binary.BigEndian.PutUint16(payload[2:], cols)
	return c.writer.write(localPeerResize, payload)
}

// CloseWrite reports a failed write as a lost daemon link like Write and Wait: an errno the caller does not know (Windows
// names a closed socket several ways) must not veto resuming a started exec.
func (c *localPeerConn) CloseWrite() error {
	if err := c.writer.write(localPeerCloseWrite, nil); err != nil {
		return localDaemonLost(err)
	}
	return nil
}
func (c *localPeerConn) Wait() (int, error) {
	select {
	case result := <-c.result:
		return result.code, result.err
	default:
	}
	if err := c.writer.write(localPeerWait, nil); err != nil {
		select {
		case result := <-c.result:
			return result.code, result.err
		default:
		}
		// The daemon closed the link (it restarted): the exec may still run, so say it was lost, not that the write failed.
		if !errors.Is(err, ErrPeerTerminalInvalid) {
			err = localDaemonLost(err)
		}
		return 1, err
	}
	select {
	case result := <-c.result:
		return result.code, result.err
	case <-c.done:
		select {
		case result := <-c.result:
			return result.code, result.err
		default:
			return 1, ErrTransportLost
		}
	}
}
func (c *localPeerConn) Close() error {
	c.once.Do(func() {
		c.stopOnce.Do(func() { close(c.stop) })
		deadline := time.Now().Add(3 * time.Second)
		// Bound the request and any preceding writer before taking its mutex.
		if deadlineErr := c.connection.SetWriteDeadline(deadline); deadlineErr != nil {
			c.closeErr = errors.Join(deadlineErr, c.connection.Close())
			<-c.done
			return
		}
		if writeErr := c.writer.write(localPeerClose, nil); writeErr == nil {
			select {
			case <-c.closed:
			case <-c.done:
			case <-time.After(time.Until(deadline)):
			}
		}
		c.closeErr = c.connection.Close()
		<-c.done
	})
	return c.closeErr
}

func (c *localPeerConn) Events() <-chan ExecEvent { return c.events }
func (c *localPeerConn) Cancel() error {
	if !c.exec {
		return ErrPeerTerminalInvalid
	}
	if err := c.writer.write(localPeerExecCancel, nil); err != nil {
		return err
	}
	select {
	case <-c.cancelAck:
		return nil
	case <-c.done:
		select {
		case <-c.cancelAck:
			return nil
		default:
			return ErrTransportLost
		}
	}
}
func (c *localPeerConn) Signal(signal string) error {
	if !c.exec || signal == "" || len(signal) > 64 {
		return ErrPeerTerminalInvalid
	}
	return c.writer.write(localPeerExecSignal, []byte(signal))
}
func (c *localPeerConn) Detach() error {
	if !c.exec {
		return ErrPeerTerminalInvalid
	}
	return c.writer.write(localPeerExecDetach, nil)
}

var _ Conn = (*localPeerConn)(nil)
var _ InputHalfCloser = (*localPeerConn)(nil)
var _ ExecConn = (*localPeerConn)(nil)
