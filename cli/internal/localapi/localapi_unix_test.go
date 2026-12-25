//go:build darwin || linux

package localapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"syscall"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"github.com/pinksaucepasta/paperboat/cli/internal/errorreport"
)

type snapshotSourceFunc func(context.Context) (Snapshot, error)

func (f snapshotSourceFunc) Snapshot(ctx context.Context) (Snapshot, error) { return f(ctx) }

type completionSourceFunc func(context.Context) (CompletionSnapshot, error)

func (f completionSourceFunc) Completions(ctx context.Context) (CompletionSnapshot, error) {
	return f(ctx)
}

type peerStreamBrokerFunc func(context.Context, Peer, PeerStreamRequest) (net.Conn, error)

func (f peerStreamBrokerFunc) OpenPeerStream(ctx context.Context, peer Peer, request PeerStreamRequest) (net.Conn, error) {
	return f(ctx, peer, request)
}

type serializedPeerStreamBody struct {
	connection net.Conn
	reading    chan struct{}
	mu         sync.Mutex
}

func (b *serializedPeerStreamBody) Read(value []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	close(b.reading)
	return b.connection.Read(value)
}

func (b *serializedPeerStreamBody) Close() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	return nil
}

func TestPeerStreamCloseInterruptsBlockedBodyRead(t *testing.T) {
	local, remote := net.Pipe()
	defer remote.Close()
	body := &serializedPeerStreamBody{connection: local, reading: make(chan struct{})}
	stream := &peerStreamConn{Conn: local, reader: body}
	readDone := make(chan error, 1)
	go func() {
		_, err := stream.Read(make([]byte, 1))
		readDone <- err
	}()
	<-body.reading

	closeDone := make(chan error, 1)
	go func() { closeDone <- stream.Close() }()
	select {
	case err := <-closeDone:
		if err != nil && !errors.Is(err, net.ErrClosed) {
			t.Fatalf("close err=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("peer stream close blocked behind an active body read")
	}
	select {
	case err := <-readDone:
		if !errors.Is(err, net.ErrClosed) && !errors.Is(err, io.ErrClosedPipe) {
			t.Fatalf("read err=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("body read was not interrupted by peer stream close")
	}
}

func TestPeerHangupWatcherCancelsWhenAuthenticatedClientProcessExits(t *testing.T) {
	command := exec.Command("/bin/sh", "-c", "sleep 30")
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	})
	socket := filepath.Join(localAPITestDir(t), "hangup.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan net.Conn, 1)
	go func() {
		connection, _ := listener.Accept()
		accepted <- connection
	}()
	client, err := net.Dial("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	server := <-accepted
	if server == nil {
		t.Fatal("Unix listener did not accept client")
	}
	defer client.Close()
	defer server.Close()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go watchPeerHangup(ctx, server, Peer{PID: command.Process.Pid}, cancel)
	if err := command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := command.Wait(); err == nil {
		t.Fatal("killed client process exited successfully")
	}
	select {
	case <-ctx.Done():
	case <-time.After(time.Second):
		t.Fatal("peer process exit did not cancel hijacked stream")
	}
}

// A dead client must end its stream at once: the exit is an event, not something noticed at the next 100 ms
// sysctl poll or after the hangup watcher's 250 ms socket poll. The median of several runs keeps one scheduler
// stall on a loaded host from failing it, while the former polling (median 100-300 ms) always did.
func TestPeerHangupWatcherCancelsPromptlyWhenClientProcessExits(t *testing.T) {
	const runs = 9
	latencies := make([]time.Duration, 0, runs)
	for run := 0; run < runs; run++ {
		command := exec.Command("/bin/sh", "-c", "sleep 30")
		if err := command.Start(); err != nil {
			t.Fatal(err)
		}
		left, right, err := unixSocketPair()
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		go watchPeerHangup(ctx, right, Peer{PID: command.Process.Pid}, cancel)
		// Let the watcher take its snapshot and settle into its socket poll before the client dies.
		time.Sleep(50 * time.Millisecond)
		_ = command.Process.Kill()
		_ = command.Wait()
		exited := time.Now()
		select {
		case <-ctx.Done():
			latencies = append(latencies, time.Since(exited))
		case <-time.After(2 * time.Second):
			t.Fatalf("run %d: peer process exit did not cancel hijacked stream", run)
		}
		cancel()
		left.Close()
		right.Close()
	}
	sort.Slice(latencies, func(a, b int) bool { return latencies[a] < latencies[b] })
	if median := latencies[runs/2]; median > 30*time.Millisecond {
		t.Fatalf("median cancel latency after client exit = %v (all %v), want <= 30ms", median, latencies)
	}
}

func unixSocketPair() (net.Conn, net.Conn, error) {
	fds, err := syscall.Socketpair(syscall.AF_UNIX, syscall.SOCK_STREAM, 0)
	if err != nil {
		return nil, nil, err
	}
	conns := make([]net.Conn, 2)
	for i, fd := range fds {
		file := os.NewFile(uintptr(fd), "socketpair")
		conn, err := net.FileConn(file)
		file.Close()
		if err != nil {
			return nil, nil, err
		}
		conns[i] = conn
	}
	return conns[0], conns[1], nil
}

func TestLocalAPIPeerStreamClosesWhenAuthenticatedClientProcessIsKilled(t *testing.T) {
	if os.Getenv("PAPERBOAT_TEST_PEER_STREAM_CHILD") == "1" {
		client, err := NewClient(os.Getenv("PAPERBOAT_TEST_PEER_STREAM_SOCKET"), time.Second)
		if err != nil {
			os.Exit(2)
		}
		request, err := NewPeerStreamRequest("machine_1", "environment_1", 2, "exec", "operation_1", "credential", time.Now().Add(time.Minute), 1024, nil)
		if err != nil {
			os.Exit(3)
		}
		stream, err := client.OpenPeerStream(context.Background(), request)
		if err != nil {
			os.Exit(4)
		}
		defer stream.Close()
		if _, err := os.Stdout.WriteString("ready\n"); err != nil {
			os.Exit(5)
		}
		_, _ = stream.Read(make([]byte, 1))
		os.Exit(6)
	}

	root := localAPITestDir(t)
	socket := filepath.Join(root, "peer-stream-process-exit.sock")
	remoteStream := make(chan net.Conn, 1)
	server, err := NewServer(ServerConfig{
		SocketPath: socket,
		OwnerUID:   os.Geteuid(),
		OwnerGID:   os.Getegid(),
		Source:     snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }),
		PeerStreams: peerStreamBrokerFunc(func(context.Context, Peer, PeerStreamRequest) (net.Conn, error) {
			local, remote := net.Pipe()
			remoteStream <- remote
			return local, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.Run(ctx) }()
	waitForSocket(t, socket)

	command := exec.Command(os.Args[0], "-test.run=^TestLocalAPIPeerStreamClosesWhenAuthenticatedClientProcessIsKilled$")
	command.Env = append(os.Environ(), "PAPERBOAT_TEST_PEER_STREAM_CHILD=1", "PAPERBOAT_TEST_PEER_STREAM_SOCKET="+socket)
	stdout, err := command.StdoutPipe()
	if err != nil {
		t.Fatal(err)
	}
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	})
	ready := make([]byte, len("ready\n"))
	if _, err := io.ReadFull(stdout, ready); err != nil || string(ready) != "ready\n" {
		t.Fatalf("child readiness=%q err=%v", ready, err)
	}
	remote := <-remoteStream
	defer remote.Close()
	if err := command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := command.Wait(); err == nil {
		t.Fatal("killed peer stream client exited successfully")
	}
	_ = remote.SetReadDeadline(time.Now().Add(time.Second))
	if _, err := remote.Read(make([]byte, 1)); !errors.Is(err, io.EOF) && !errors.Is(err, net.ErrClosed) && !errors.Is(err, io.ErrClosedPipe) {
		t.Fatalf("daemon-owned peer stream remained open after client death: %v", err)
	}
	cancel()
	if err := <-serverDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("server err=%v", err)
	}
}

func TestLocalAPIPeerStreamSetupCancelsWhenAuthenticatedClientProcessIsKilled(t *testing.T) {
	if os.Getenv("PAPERBOAT_TEST_PEER_STREAM_SETUP_CHILD") == "1" {
		client, err := NewClient(os.Getenv("PAPERBOAT_TEST_PEER_STREAM_SOCKET"), time.Minute)
		if err != nil {
			os.Exit(2)
		}
		request, err := NewPeerStreamRequest("machine_1", "environment_1", 2, "exec", "operation_1", "credential", time.Now().Add(time.Minute), 1024, nil)
		if err != nil {
			os.Exit(3)
		}
		_, _ = client.OpenPeerStream(context.Background(), request)
		os.Exit(4)
	}

	root := localAPITestDir(t)
	socket := filepath.Join(root, "peer-stream-setup-process-exit.sock")
	setupStarted := make(chan struct{})
	setupCanceled := make(chan struct{})
	server, err := NewServer(ServerConfig{
		SocketPath: socket,
		OwnerUID:   os.Geteuid(),
		OwnerGID:   os.Getegid(),
		Source:     snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }),
		PeerStreams: peerStreamBrokerFunc(func(ctx context.Context, _ Peer, _ PeerStreamRequest) (net.Conn, error) {
			close(setupStarted)
			<-ctx.Done()
			close(setupCanceled)
			return nil, ctx.Err()
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	// The handler reports the canceled setup after the broker returns, on a goroutine Server.Run does not wait for.
	// Wait for that report here: left running, it called the next test's global fault observer (a data race that
	// failed TestPeerStreamCancellationJoinsBothCopyWorkers under -shuffle).
	reported := make(chan struct{}, 1)
	restore := errorreport.InstallFaultObserver(func(context.Context, errorreport.Fault) {
		select {
		case reported <- struct{}{}:
		default:
		}
	})
	defer restore()
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.Run(ctx) }()
	waitForSocket(t, socket)

	command := exec.Command(os.Args[0], "-test.run=^TestLocalAPIPeerStreamSetupCancelsWhenAuthenticatedClientProcessIsKilled$")
	command.Env = append(os.Environ(), "PAPERBOAT_TEST_PEER_STREAM_SETUP_CHILD=1", "PAPERBOAT_TEST_PEER_STREAM_SOCKET="+socket)
	if err := command.Start(); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_ = command.Process.Kill()
		_ = command.Wait()
	})
	select {
	case <-setupStarted:
	case <-time.After(time.Second):
		t.Fatal("peer stream setup did not start")
	}
	if err := command.Process.Kill(); err != nil {
		t.Fatal(err)
	}
	if err := command.Wait(); err == nil {
		t.Fatal("killed peer stream client exited successfully")
	}
	select {
	case <-setupCanceled:
	case <-time.After(time.Second):
		t.Fatal("peer process exit did not cancel in-flight stream setup")
	}
	select {
	case <-reported:
	case <-time.After(30 * time.Second):
		t.Fatal("the canceled setup was never reported")
	}
	cancel()
	if err := <-serverDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("server err=%v", err)
	}
}

func TestLocalAPIPeerStreamUpgradeIsAuthenticatedAndBidirectional(t *testing.T) {
	root := localAPITestDir(t)
	socket := filepath.Join(root, "peer-stream.sock")
	server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }), PeerStreams: peerStreamBrokerFunc(func(_ context.Context, peer Peer, request PeerStreamRequest) (net.Conn, error) {
		if peer.UID != os.Geteuid() || request.Consumer != "exec" {
			return nil, ErrPermission
		}
		local, remote := net.Pipe()
		go func() { defer remote.Close(); _, _ = remote.Write([]byte("reply")) }()
		return local, nil
	})})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	waitForSocket(t, socket)
	client, err := NewClient(socket, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	request, err := NewPeerStreamRequest("machine_1", "environment_1", 2, "exec", "operation_1", "credential", time.Now().Add(time.Minute), 1024, nil)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := client.OpenPeerStream(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	buffer := make([]byte, 5)
	if _, err := stream.Read(buffer); err != nil || string(buffer) != "reply" {
		t.Fatalf("read=%q err=%v", buffer, err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("server err=%v", err)
	}
}

func TestPendingPeerStreamRequestDefersCredentialValidation(t *testing.T) {
	request, err := NewPendingPeerStreamRequest("machine_1", "environment_1", 2, "exec", "operation_1", time.Now().Add(time.Minute), 1024, nil)
	if err != nil {
		t.Fatal(err)
	}
	if request.Validate(time.Now().UTC()) == nil || request.ValidatePending(time.Now().UTC()) != nil {
		t.Fatal("pending request was accepted as authorized or rejected as pending")
	}
	// Only a consumer the daemon can fill (IssuePeerStream: exec, ssh) may be pending; a pending terminal used to pass
	// here and fail later inside the daemon with a generic error.
	for _, consumer := range []string{"terminal", "config_compare", "recording", "health_probe"} {
		if _, err := NewPendingPeerStreamRequest("machine_1", "environment_1", 2, consumer, "operation_1", time.Now().Add(time.Minute), 1024, nil); err == nil {
			t.Fatalf("a pending %s request the daemon cannot fill was accepted", consumer)
		}
	}
}

func TestLocalAPIPeerStreamOutlivesHTTPTimeout(t *testing.T) {
	root := localAPITestDir(t)
	socket := filepath.Join(root, "peer-stream-timeout.sock")
	remoteStream := make(chan net.Conn, 1)
	const serverTimeout = 50 * time.Millisecond
	server, err := NewServer(ServerConfig{
		SocketPath: socket,
		OwnerUID:   os.Geteuid(),
		OwnerGID:   os.Getegid(),
		Source:     snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }),
		Timeout:    serverTimeout,
		PeerStreams: peerStreamBrokerFunc(func(context.Context, Peer, PeerStreamRequest) (net.Conn, error) {
			local, remote := net.Pipe()
			remoteStream <- remote
			return local, nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	waitForSocket(t, socket)
	client, err := NewClient(socket, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	request, err := NewPeerStreamRequest("machine_1", "environment_1", 2, "exec", "operation_1", "credential", time.Now().Add(time.Minute), 1024, nil)
	if err != nil {
		t.Fatal(err)
	}
	stream, err := client.OpenPeerStream(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	defer stream.Close()
	remote := <-remoteStream
	defer remote.Close()

	time.Sleep(3 * serverTimeout)
	deadline := time.Now().Add(time.Second)
	if err := stream.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	if err := remote.SetDeadline(deadline); err != nil {
		t.Fatal(err)
	}
	clientToRemote := []byte("client-to-remote")
	if _, err := stream.Write(clientToRemote); err != nil {
		t.Fatal(err)
	}
	buffer := make([]byte, len(clientToRemote))
	if _, err := io.ReadFull(remote, buffer); err != nil || !bytes.Equal(buffer, clientToRemote) {
		t.Fatalf("remote read=%q err=%v", buffer, err)
	}
	remoteToClient := []byte("remote-to-client")
	if _, err := remote.Write(remoteToClient); err != nil {
		t.Fatal(err)
	}
	buffer = make([]byte, len(remoteToClient))
	if _, err := io.ReadFull(stream, buffer); err != nil || !bytes.Equal(buffer, remoteToClient) {
		t.Fatalf("client read=%q err=%v", buffer, err)
	}

	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("server err=%v", err)
	}
}

func TestLocalAPIPeerStreamPreservesBinaryBytesAndHalfClose(t *testing.T) {
	listener, err := net.ListenTCP("tcp4", &net.TCPAddr{IP: net.ParseIP("127.0.0.1")})
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	root := localAPITestDir(t)
	socket := filepath.Join(root, "peer-stream-raw.sock")
	server, err := NewServer(ServerConfig{
		SocketPath: socket,
		OwnerUID:   os.Geteuid(),
		OwnerGID:   os.Getegid(),
		Source:     snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }),
		PeerStreams: peerStreamBrokerFunc(func(context.Context, Peer, PeerStreamRequest) (net.Conn, error) {
			return net.DialTCP("tcp4", nil, listener.Addr().(*net.TCPAddr))
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	waitForSocket(t, socket)

	payload := make([]byte, 1<<20)
	for index := range payload {
		payload[index] = byte(index * 31)
	}
	want := append([]byte(nil), payload...)
	remoteDone := make(chan error, 1)
	go func() {
		connection, acceptErr := listener.AcceptTCP()
		if acceptErr != nil {
			remoteDone <- acceptErr
			return
		}
		defer connection.Close()
		// A small receive window makes the 1 MiB write wait for this reader. 1 KiB left TCP a 2 KiB window, one
		// delayed-ACK round (~40 ms) per window: 15 s a run. 64 KiB keeps the wait and takes milliseconds.
		_ = connection.SetReadBuffer(64 << 10)
		time.Sleep(50 * time.Millisecond)
		got, readErr := io.ReadAll(connection)
		if readErr == nil && !bytes.Equal(got, want) {
			readErr = errors.New("raw local SSH bytes changed")
		}
		if readErr == nil {
			_, readErr = connection.Write(got)
			_ = connection.CloseWrite()
		}
		remoteDone <- readErr
	}()

	client, err := NewClient(socket, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	request, err := NewPeerStreamRequest("machine_1", "environment_1", 2, "ssh", "operation_ssh_1", "credential", time.Now().Add(time.Minute), 1<<40, json.RawMessage(`{"protocol":"v1"}`))
	if err != nil {
		t.Fatal(err)
	}
	stream, err := client.OpenPeerStream(context.Background(), request)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := stream.Write(payload); err != nil {
		t.Fatal(err)
	}
	half, ok := stream.(interface{ CloseWrite() error })
	if !ok {
		t.Fatal("raw local peer stream does not expose half-close")
	}
	if err := half.CloseWrite(); err != nil {
		t.Fatal(err)
	}
	reply, err := io.ReadAll(stream)
	_ = stream.Close()
	if err != nil || !bytes.Equal(reply, want) {
		t.Fatalf("reply bytes=%d err=%v", len(reply), err)
	}
	if err := <-remoteDone; err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("server err=%v", err)
	}
}

func TestLocalAPIPeerStreamCancellationInterruptsSetup(t *testing.T) {
	for _, shutdown := range []bool{false, true} {
		t.Run(fmt.Sprintf("service_shutdown_%t", shutdown), func(t *testing.T) {
			root := localAPITestDir(t)
			socket := filepath.Join(root, "peer-stream-cancel.sock")
			started := make(chan struct{})
			canceled := make(chan error, 1)
			server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }), PeerStreams: peerStreamBrokerFunc(func(ctx context.Context, _ Peer, _ PeerStreamRequest) (net.Conn, error) {
				close(started)
				<-ctx.Done()
				canceled <- context.Cause(ctx)
				return nil, ctx.Err()
			})})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancelServer := context.WithCancel(context.Background())
			defer cancelServer()
			done := make(chan error, 1)
			go func() { done <- server.Run(ctx) }()
			waitForSocket(t, socket)
			client, err := NewClient(socket, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			request, err := NewPeerStreamRequest("machine_1", "environment_1", 2, "exec", "operation_1", "credential", time.Now().Add(time.Minute), 1024, nil)
			if err != nil {
				t.Fatal(err)
			}
			requestCtx, cancelRequest := context.WithCancel(context.Background())
			result := make(chan error, 1)
			go func() {
				_, openErr := client.OpenPeerStream(requestCtx, request)
				result <- openErr
			}()
			select {
			case <-started:
			case <-time.After(time.Second):
				t.Fatal("peer setup did not start")
			}
			if shutdown {
				cancelServer()
			} else {
				cancelRequest()
			}
			defer cancelRequest()
			select {
			case err := <-result:
				if err == nil {
					t.Fatal("canceled peer setup unexpectedly succeeded")
				}
			case <-time.After(time.Second):
				t.Fatal("peer setup did not return after cancellation")
			}
			select {
			case cause := <-canceled:
				if shutdown && cause != errLocalServiceStopping {
					t.Fatalf("service shutdown lost owning cause: %v", cause)
				}
				if !shutdown && cause != context.Canceled {
					t.Fatalf("caller cancellation changed cause: %v", cause)
				}
			case <-time.After(time.Second):
				t.Fatal("server peer setup did not observe cancellation")
			}
			cancelServer()
			select {
			case <-done:
			case <-time.After(time.Second):
				t.Fatal("server did not stop")
			}
		})
	}
}

func TestDecodeRemoteErrorAcceptsServerEnvelope(t *testing.T) {
	body := `{"schema":"paperboat.local-api/v1","code":"peer_stream_unavailable","message":"peer stream is unavailable","request_id":"req_0123456789abcdef01234567"}`
	err := decodeRemoteErrorReader(http.StatusServiceUnavailable, strings.NewReader(body))
	if err == nil || err.Error() != "peer_stream_unavailable: peer stream is unavailable" {
		t.Fatalf("error=%v", err)
	}
	remote, ok := err.(*RemoteError)
	if !ok || remote.Code != "peer_stream_unavailable" || remote.Message != "peer stream is unavailable" || remote.RequestID == "" {
		t.Fatalf("remote error details=%#v", err)
	}
}

func TestDecodeRemoteExecStartUncertainPreservesTypedCause(t *testing.T) {
	body := `{"schema":"paperboat.local-api/v1","code":"exec_start_uncertain","message":"remote execution start outcome is uncertain","request_id":"req_0123456789abcdef01234567"}`
	err := decodeRemoteErrorReader(http.StatusServiceUnavailable, strings.NewReader(body))
	if !errors.Is(err, ErrExecStartUncertain) {
		t.Fatalf("error=%v", err)
	}
}

func TestWriteErrorBoundsFinalEnvelopeMessage(t *testing.T) {
	recorder := httptest.NewRecorder()
	writeError(recorder, http.StatusServiceUnavailable, "req_0123456789abcdef01234567", "peer_stream_unavailable", "peer stream is unavailable: "+strings.Repeat("x", 3000))
	err := decodeRemoteErrorReader(recorder.Code, recorder.Body)
	remote, ok := err.(*RemoteError)
	if !ok || len(remote.Message) != maximumText || remote.Code != "peer_stream_unavailable" {
		t.Fatalf("remote error=%#v", err)
	}
}

type diagnosticServiceFake struct {
	snapshot DiagnosticSnapshot
	marker   string
	bundle   diagnostics.Bundle
	delay    time.Duration // how long creating the bundle takes
}

func (s *diagnosticServiceFake) Diagnostics(context.Context) (DiagnosticSnapshot, error) {
	return s.snapshot, nil
}
func (s *diagnosticServiceFake) RecordBugreportMarker(_ context.Context, phase string) error {
	s.marker = phase
	return nil
}
func (s *diagnosticServiceFake) CreateBugreport(ctx context.Context) (diagnostics.Bundle, error) {
	select {
	case <-time.After(s.delay):
		return s.bundle, nil
	case <-ctx.Done():
		return diagnostics.Bundle{}, ctx.Err()
	}
}

type staleAuthority bool

func (s staleAuthority) CanRemoveStaleSocket(context.Context, string) bool { return bool(s) }

type staleAuthorityFunc func(context.Context, string) bool

func (f staleAuthorityFunc) CanRemoveStaleSocket(ctx context.Context, path string) bool {
	return f(ctx, path)
}

type observationSinkFunc func(context.Context, Peer, TransportObservation) error

func (f observationSinkFunc) PublishObservation(ctx context.Context, peer Peer, observation TransportObservation) error {
	return f(ctx, peer, observation)
}

func TestLocalAPIServesStrictSnapshotToOSPeer(t *testing.T) {
	root := localAPITestDir(t)
	socket := filepath.Join(root, "paperboat.sock")
	var mu sync.Mutex
	var observed Peer
	server, err := NewServer(ServerConfig{
		SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Timeout: time.Second,
		Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }),
		Authorize: func(peer Peer) bool {
			mu.Lock()
			observed = peer
			mu.Unlock()
			return peer.UID == os.Geteuid()
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	waitForSocket(t, socket)
	client, err := NewClient(socket, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	snapshot, err := client.Snapshot(context.Background())
	if err != nil || snapshot.Generation != 7 || len(snapshot.Machines) != 1 || snapshot.Machines[0].SelectedPath != "relay" {
		t.Fatalf("snapshot=%#v err=%v", snapshot, err)
	}
	mu.Lock()
	peer := observed
	mu.Unlock()
	if peer.UID != os.Geteuid() || peer.GID < 0 || peer.PID <= 0 {
		t.Fatalf("peer=%#v", peer)
	}
	info, err := os.Stat(socket)
	if err != nil || info.Mode().Perm() != 0o600 || fileOwner(info) != os.Geteuid() {
		t.Fatalf("socket info=%#v err=%v", info, err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("run err=%v", err)
	}
	if _, err := os.Lstat(socket); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("socket was not cleaned up: %v", err)
	}
}

func TestLocalAPIServesOwnerAuthorizedCompletionProjection(t *testing.T) {
	root := localAPITestDir(t)
	socket := filepath.Join(root, "paperboat.sock")
	now := time.Now().UTC()
	completion := CompletionSnapshot{Schema: CompletionSchemaV1, ObservedAt: now, Items: []CompletionItem{{Kind: "machine", Value: "studio", Description: "Studio - ready", EnvironmentID: "environment_1"}, {Kind: "session", Value: "shell", Description: "shell - running", EnvironmentID: "environment_1"}}}
	server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }), Completions: completionSourceFunc(func(context.Context) (CompletionSnapshot, error) { return completion, nil })})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	waitForSocket(t, socket)
	client, _ := NewClient(socket, time.Second)
	got, err := client.Completions(context.Background())
	if err != nil || len(got.Items) != 2 || got.Items[1].Value != "shell" {
		t.Fatalf("completion=%#v err=%v", got, err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("server err=%v", err)
	}
}

func TestLocalAPIDiagnosticOperationsUseSeparateAuthorization(t *testing.T) {
	now := time.Now().UTC()
	event, _ := diagnostics.NewEvent(now, "daemon", "lifecycle", "info", map[string]string{"state": "ready"})
	service := &diagnosticServiceFake{snapshot: DiagnosticSnapshot{Schema: DiagnosticSnapshotSchemaV1, ObservedAt: now, Recent: []diagnostics.Event{event}}, bundle: diagnostics.Bundle{Schema: diagnostics.BundleSchemaV1, Correlation: "support_01234567-89ab-4def-8123-456789abcdef", CreatedAt: now, Path: "/tmp/bugreport.zip", Bytes: 100, Categories: []string{"manifest", "recent_events", "redacted_events", "status"}}}
	// F21-164: creating a bundle may outlast the generic request timeout on a loaded host; it has its own budget.
	service.delay = 300 * time.Millisecond
	server, err := NewServer(ServerConfig{SocketPath: filepath.Join(localAPITestDir(t), "api.sock"), OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Timeout: 100 * time.Millisecond, Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }), Diagnostics: service, AuthorizeDiagnostics: func(peer Peer) bool { return peer.PID == 42 }})
	if err != nil {
		t.Fatal(err)
	}
	for _, path := range []string{"/v1/diagnostics", "/v1/diagnostics/bugreport-marker", "/v1/bugreports"} {
		request := httptest.NewRequest(http.MethodGet, path, nil).WithContext(context.WithValue(context.Background(), peerContextKey{}, Peer{UID: os.Geteuid(), PID: 41}))
		recorder := httptest.NewRecorder()
		server.handler().ServeHTTP(recorder, request)
		if recorder.Code != http.StatusForbidden {
			t.Fatalf("path=%s status=%d", path, recorder.Code)
		}
	}
	peerCtx := context.WithValue(context.Background(), peerContextKey{}, Peer{UID: os.Geteuid(), PID: 42})
	request := httptest.NewRequest(http.MethodGet, "/v1/diagnostics", nil).WithContext(peerCtx)
	recorder := httptest.NewRecorder()
	server.handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK {
		t.Fatalf("diagnostics status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	markerBody := `{"schema":"paperboat.bugreport-marker/v1","phase":"start"}`
	request = httptest.NewRequest(http.MethodPost, "/v1/diagnostics/bugreport-marker", strings.NewReader(markerBody)).WithContext(peerCtx)
	request.Header.Set("Content-Type", "application/json")
	recorder = httptest.NewRecorder()
	server.handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusNoContent || service.marker != "start" {
		t.Fatalf("marker status=%d marker=%q body=%s", recorder.Code, service.marker, recorder.Body.String())
	}
	request = httptest.NewRequest(http.MethodPost, "/v1/bugreports", nil).WithContext(peerCtx)
	recorder = httptest.NewRecorder()
	server.handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusOK || !strings.Contains(recorder.Body.String(), service.bundle.Correlation) {
		t.Fatalf("bundle status=%d body=%s", recorder.Code, recorder.Body.String())
	}
}

func TestLocalAPIPublishesStrictOwnerTransportObservations(t *testing.T) {
	root := localAPITestDir(t)
	socket := filepath.Join(root, "paperboat.sock")
	var mu sync.Mutex
	var received TransportObservation
	server, err := NewServer(ServerConfig{
		SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }),
		Observations: observationSinkFunc(func(_ context.Context, peer Peer, observation TransportObservation) error {
			if peer.UID != os.Geteuid() || peer.PID <= 0 {
				return ErrPermission
			}
			mu.Lock()
			received = observation
			mu.Unlock()
			return nil
		}),
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	waitForSocket(t, socket)
	client, _ := NewClient(socket, time.Second)
	now := time.Now().UTC()
	observation := TransportObservation{Schema: ObservationSchemaV1, SourceID: "source_1", Sequence: 1, ObservedAt: now, ExpiresAt: now.Add(15 * time.Second), MachineID: "machine_1", ActiveConsumers: 1, SelectedPath: "relay", RelayRegion: "bom", NATMappingIPv4: "unknown", NATMappingIPv6: "unknown", CaptivePortal: "unknown", PMTU: "unknown", RouterProtocol: "unknown", RouterMapping: "unknown", MappingLifetime: "unknown"}
	if err := client.PublishTransportObservation(context.Background(), observation); err != nil {
		t.Fatal(err)
	}
	mu.Lock()
	got := received
	mu.Unlock()
	if got.SourceID != observation.SourceID || got.Sequence != 1 || got.SelectedPath != "relay" || got.RelayRegion != "bom" {
		t.Fatalf("observation=%#v", got)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("server err=%v", err)
	}
}

func TestLocalAPIRejectsInvalidAndStaleTransportObservations(t *testing.T) {
	server, err := NewServer(ServerConfig{
		SocketPath: filepath.Join(localAPITestDir(t), "api.sock"), OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(),
		Source:       snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }),
		Observations: observationSinkFunc(func(context.Context, Peer, TransportObservation) error { return ErrStaleObservation }),
	})
	if err != nil {
		t.Fatal(err)
	}
	peerCtx := context.WithValue(context.Background(), peerContextKey{}, Peer{UID: os.Geteuid(), GID: os.Getegid(), PID: os.Getpid()})
	now := time.Now().UTC()
	valid := TransportObservation{Schema: ObservationSchemaV1, SourceID: "source_1", Sequence: 1, ObservedAt: now, ExpiresAt: now.Add(15 * time.Second), MachineID: "machine_1", ActiveConsumers: 1, SelectedPath: "direct", NATMappingIPv4: "unknown", NATMappingIPv6: "unknown", CaptivePortal: "unknown", PMTU: "unknown", RouterProtocol: "unknown", RouterMapping: "unknown", MappingLifetime: "unknown"}
	body, _ := json.Marshal(valid)
	request := httptest.NewRequest(http.MethodPost, "/v1/observations/transport", bytes.NewReader(body)).WithContext(peerCtx)
	request.Header.Set("Content-Type", "application/json")
	recorder := httptest.NewRecorder()
	server.handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusConflict {
		t.Fatalf("stale status=%d body=%s", recorder.Code, recorder.Body.String())
	}
	for _, test := range []struct {
		method, contentType, body string
	}{
		{http.MethodGet, "application/json", string(body)},
		{http.MethodPost, "text/plain", string(body)},
		{http.MethodPost, "application/json", `{"schema":"paperboat.transport-observation/v1"}`},
		{http.MethodPost, "application/json", string(body[:len(body)-1]) + `,"unknown":true}`},
	} {
		request = httptest.NewRequest(test.method, "/v1/observations/transport", strings.NewReader(test.body)).WithContext(peerCtx)
		request.Header.Set("Content-Type", test.contentType)
		recorder = httptest.NewRecorder()
		server.handler().ServeHTTP(recorder, request)
		if recorder.Code < 400 || recorder.Code >= 500 {
			t.Fatalf("method=%s content=%s status=%d body=%s", test.method, test.contentType, recorder.Code, recorder.Body.String())
		}
	}
}

func TestLocalAPIRejectsUnauthorizedPeerMethodAndBody(t *testing.T) {
	server, err := NewServer(ServerConfig{SocketPath: filepath.Join(localAPITestDir(t), "api.sock"), OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil })})
	if err != nil {
		t.Fatal(err)
	}
	request := httptest.NewRequest(http.MethodGet, "/v1/snapshot", nil).WithContext(context.WithValue(context.Background(), peerContextKey{}, Peer{UID: os.Geteuid() + 1, GID: os.Getegid(), PID: os.Getpid()}))
	recorder := httptest.NewRecorder()
	server.handler().ServeHTTP(recorder, request)
	if recorder.Code != http.StatusForbidden || recorder.Header().Get("X-Paperboat-Protocol") != ProtocolV1 {
		t.Fatalf("status=%d headers=%v body=%s", recorder.Code, recorder.Header(), recorder.Body.String())
	}
	for _, test := range []struct {
		method      string
		contentType string
		want        int
	}{
		{http.MethodPost, "", http.StatusMethodNotAllowed},
		{http.MethodGet, "application/json", http.StatusBadRequest},
	} {
		request = httptest.NewRequest(test.method, "/v1/snapshot", nil).WithContext(context.WithValue(context.Background(), peerContextKey{}, Peer{UID: os.Geteuid(), GID: os.Getegid(), PID: os.Getpid()}))
		request.Header.Set("Content-Type", test.contentType)
		recorder = httptest.NewRecorder()
		server.handler().ServeHTTP(recorder, request)
		if recorder.Code != test.want {
			t.Fatalf("method=%s content-type=%q status=%d body=%s", test.method, test.contentType, recorder.Code, recorder.Body.String())
		}
	}
}

func TestLocalAPIRelayInventoryRequiresOwnerAndReturnsCurrentCandidates(t *testing.T) {
	const node = "relay_1"
	server, err := NewServer(ServerConfig{
		SocketPath: filepath.Join(localAPITestDir(t), "api.sock"), OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(),
		Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }),
		RelayInventory: func(context.Context) (RelayInventory, error) {
			return RelayInventory{Schema: RelayInventorySchemaV1, Candidates: []RelayCandidate{{NodeID: node, Region: "fsn1", State: "ready", ObservedAt: 100, ExpiresAt: 130, Roles: []string{"relay"}, Transports: []string{"derp_quic"}}}}, nil
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, test := range []struct {
		name   string
		uid    int
		method string
		want   int
	}{
		{"owner", os.Geteuid(), http.MethodGet, http.StatusOK},
		{"other-user", os.Geteuid() + 1, http.MethodGet, http.StatusForbidden},
		{"wrong-method", os.Geteuid(), http.MethodPost, http.StatusMethodNotAllowed},
	} {
		t.Run(test.name, func(t *testing.T) {
			request := httptest.NewRequest(test.method, "/v1/relay-inventory", nil).WithContext(context.WithValue(context.Background(), peerContextKey{}, Peer{UID: test.uid, GID: os.Getegid(), PID: os.Getpid()}))
			recorder := httptest.NewRecorder()
			server.handler().ServeHTTP(recorder, request)
			if recorder.Code != test.want {
				t.Fatalf("status=%d body=%s", recorder.Code, recorder.Body.String())
			}
			if test.want == http.StatusOK {
				var inventory RelayInventory
				if err := json.Unmarshal(recorder.Body.Bytes(), &inventory); err != nil || inventory.Validate() != nil || len(inventory.Candidates) != 1 || inventory.Candidates[0].NodeID != node {
					t.Fatalf("inventory=%+v err=%v", inventory, err)
				}
			}
		})
	}
}

func TestLocalAPIRequiresAuthorityBeforeRemovingStaleSocket(t *testing.T) {
	root := localAPITestDir(t)
	socket := filepath.Join(root, "api.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: socket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	if err := listener.Close(); err != nil {
		t.Fatal(err)
	}
	newServer := func(stale StaleSocketAuthority) *Server {
		server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }), Stale: stale})
		if err != nil {
			t.Fatal(err)
		}
		return server
	}
	if listener, err := newServer(nil).listen(context.Background()); !errors.Is(err, ErrUnsafeSocket) || listener != nil {
		t.Fatalf("listener=%v err=%v", listener, err)
	}
	server := newServer(staleAuthority(true))
	active, err := server.listen(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	_ = active.Close()
	_ = os.Remove(socket)
	if err := os.WriteFile(socket, []byte("not a socket"), 0o600); err != nil {
		t.Fatal(err)
	}
	if listener, err := server.listen(context.Background()); !errors.Is(err, ErrUnsafeSocket) || listener != nil {
		t.Fatalf("unsafe file listener=%v err=%v", listener, err)
	}
}

func TestLocalAPINeverRemovesReplacementAtSocketPath(t *testing.T) {
	root := localAPITestDir(t)
	socket := filepath.Join(root, "api.sock")
	server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Timeout: time.Second, Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil })})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	waitForSocket(t, socket)
	if err := os.Remove(socket); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(socket, []byte("replacement"), 0o600); err != nil {
		t.Fatal(err)
	}
	cancel()
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("run err=%v", err)
	}
	value, err := os.ReadFile(socket)
	if err != nil || string(value) != "replacement" {
		t.Fatalf("replacement value=%q err=%v", value, err)
	}

	replacementSocketPath := filepath.Join(root, "replacement.sock")
	replacementServer, err := NewServer(ServerConfig{SocketPath: replacementSocketPath, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil })})
	if err != nil {
		t.Fatal(err)
	}
	owned, err := replacementServer.listen(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Remove(replacementSocketPath); err != nil {
		t.Fatal(err)
	}
	replacement, err := net.ListenUnix("unix", &net.UnixAddr{Name: replacementSocketPath, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	replacement.SetUnlinkOnClose(false)
	_ = owned.Close()
	replacementServer.cleanup()
	if info, err := os.Lstat(replacementSocketPath); err != nil || info.Mode()&os.ModeSocket == 0 {
		t.Fatalf("replacement socket was removed: info=%v err=%v", info, err)
	}
	_ = replacement.Close()
	_ = os.Remove(replacementSocketPath)

	staleSocket := filepath.Join(root, "stale.sock")
	listener, err := net.ListenUnix("unix", &net.UnixAddr{Name: staleSocket, Net: "unix"})
	if err != nil {
		t.Fatal(err)
	}
	listener.SetUnlinkOnClose(false)
	_ = listener.Close()
	staleServer, err := NewServer(ServerConfig{SocketPath: staleSocket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }), Stale: staleAuthorityFunc(func(context.Context, string) bool {
		_ = os.Remove(staleSocket)
		_ = os.WriteFile(staleSocket, []byte("replacement"), 0o600)
		return true
	})})
	if err != nil {
		t.Fatal(err)
	}
	if active, err := staleServer.listen(context.Background()); !errors.Is(err, ErrUnsafeSocket) || active != nil {
		t.Fatalf("active=%v err=%v", active, err)
	}
	if value, err := os.ReadFile(staleSocket); err != nil || string(value) != "replacement" {
		t.Fatalf("stale replacement value=%q err=%v", value, err)
	}
}

func TestLocalAPIClientRejectsUnknownFieldsAndVersion(t *testing.T) {
	unknown := `{"schema":"paperboat.status/v1","generation":1,"observed_at":"2026-08-04T01:02:03Z","daemon_state":"ready","machines":[],"unknown":true}`
	valid := `{"schema":"paperboat.status/v1","generation":1,"observed_at":"2026-08-04T01:02:03Z","daemon_state":"ready","daemon_version":"dev","machines":[]}`
	for name, response := range map[string]string{
		"unknown field": rawHTTPResponse(ProtocolV1, unknown),
		"wrong version": rawHTTPResponse("paperboat.local-api/v2", valid),
	} {
		t.Run(name, func(t *testing.T) {
			socket := filepath.Join(localAPITestDir(t), "api.sock")
			listener, err := net.Listen("unix", socket)
			if err != nil {
				t.Fatal(err)
			}
			defer listener.Close()
			go func() {
				connection, acceptErr := listener.Accept()
				if acceptErr == nil {
					buffer := make([]byte, 4096)
					_, _ = connection.Read(buffer)
					_, _ = connection.Write([]byte(response))
					_ = connection.Close()
				}
			}()
			client, _ := NewClient(socket, time.Second)
			_, err = client.Snapshot(context.Background())
			if name == "wrong version" {
				if !errors.Is(err, ErrVersionMismatch) {
					t.Fatalf("err=%v", err)
				}
			} else if !errors.Is(err, ErrInvalidResponse) {
				t.Fatalf("err=%v", err)
			}
		})
	}
}

func TestLocalAPIWatchStreamsSnapshotFirstAndFutureGenerations(t *testing.T) {
	root := localAPITestDir(t)
	socket := filepath.Join(root, "api.sock")
	initial := validSnapshot()
	store, err := NewSnapshotStore(&initial)
	if err != nil {
		t.Fatal(err)
	}
	server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: store, Timeout: time.Second, WatchDuration: time.Minute, MaxWatchEvents: 8})
	if err != nil {
		t.Fatal(err)
	}
	serverCtx, stopServer := context.WithCancel(context.Background())
	serverDone := make(chan error, 1)
	go func() { serverDone <- server.Run(serverCtx) }()
	waitForSocket(t, socket)
	client, _ := NewClient(socket, 2*time.Second)
	watchCtx, cancelWatch := context.WithCancel(context.Background())
	updates, watchErrors := client.Watch(watchCtx, 0)
	first := <-updates
	if first.Generation != initial.Generation {
		t.Fatalf("first generation=%d", first.Generation)
	}
	next := validSnapshot()
	next.Generation++
	next.DaemonState = "degraded"
	if _, err := store.Publish(next); err != nil {
		t.Fatal(err)
	}
	second := <-updates
	if second.Generation != next.Generation || second.DaemonState != "degraded" {
		t.Fatalf("second=%#v", second)
	}
	cancelWatch()
	select {
	case err := <-watchErrors:
		if err != nil && !errors.Is(err, context.Canceled) {
			t.Fatalf("watch err=%v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("watch did not stop after cancellation")
	}
	stopServer()
	if err := <-serverDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("server err=%v", err)
	}
}

func TestLocalAPIWatchRejectsInvalidCursorAndDuplicateEvents(t *testing.T) {
	server, err := NewServer(ServerConfig{SocketPath: filepath.Join(localAPITestDir(t), "api.sock"), OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil })})
	if err != nil {
		t.Fatal(err)
	}
	for _, target := range []string{"/v1/watch", "/v1/watch?after=x", "/v1/watch?after=1&extra=2"} {
		request := httptest.NewRequest(http.MethodGet, target, nil).WithContext(context.WithValue(context.Background(), peerContextKey{}, Peer{UID: os.Geteuid(), GID: os.Getegid(), PID: os.Getpid()}))
		request.Header.Set("Accept", "application/x-ndjson")
		recorder := httptest.NewRecorder()
		server.handler().ServeHTTP(recorder, request)
		if recorder.Code != http.StatusBadRequest {
			t.Fatalf("target=%q status=%d body=%s", target, recorder.Code, recorder.Body.String())
		}
	}

	snapshot := validSnapshot()
	event, _ := json.Marshal(StatusEvent{Schema: StatusEventSchemaV1, Snapshot: snapshot})
	body := string(event) + "\n" + string(event) + "\n"
	socket := filepath.Join(localAPITestDir(t), "watch.sock")
	listener, err := net.Listen("unix", socket)
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	go func() {
		connection, acceptErr := listener.Accept()
		if acceptErr == nil {
			buffer := make([]byte, 4096)
			_, _ = connection.Read(buffer)
			response := fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/x-ndjson\r\nX-Paperboat-Protocol: %s\r\nContent-Length: %d\r\n\r\n%s", ProtocolV1, len(body), body)
			_, _ = connection.Write([]byte(response))
			_ = connection.Close()
		}
	}()
	client, _ := NewClient(socket, time.Second)
	updates, failures := client.Watch(context.Background(), 0)
	if first := <-updates; first.Generation != snapshot.Generation {
		t.Fatalf("first=%#v", first)
	}
	if err := <-failures; !errors.Is(err, ErrInvalidResponse) {
		t.Fatalf("err=%v", err)
	}
}

func rawHTTPResponse(protocolVersion, body string) string {
	return fmt.Sprintf("HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nX-Paperboat-Protocol: %s\r\nContent-Length: %d\r\n\r\n%s", protocolVersion, len(body), body)
}

func waitForSocket(t *testing.T, path string) {
	t.Helper()
	deadline := time.Now().Add(30 * time.Second)
	for delay := time.Millisecond; ; delay = min(2*delay, 50*time.Millisecond) {
		transport := &http.Transport{DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			return (&net.Dialer{}).DialContext(ctx, "unix", path)
		}}
		client := &http.Client{Transport: transport, Timeout: 5 * time.Second}
		request, err := http.NewRequest(http.MethodGet, "http://paperboat.local/v1/snapshot", nil)
		if err != nil {
			t.Fatal(err)
		}
		response, err := client.Do(request)
		if err == nil {
			_ = response.Body.Close()
			transport.CloseIdleConnections()
			return
		}
		transport.CloseIdleConnections()
		if time.Now().After(deadline) {
			t.Fatalf("local API did not become ready: %v", err)
		}
		time.Sleep(delay)
	}
}

func localAPITestDir(t *testing.T) string {
	t.Helper()
	root, err := os.MkdirTemp("/tmp", "pb-la-")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(root) })
	return root
}

type environmentLaunchDenial struct{}

func (environmentLaunchDenial) Error() string        { return "private ENV value must never escape" }
func (environmentLaunchDenial) LocalAPICode() string { return "environment_unavailable" }

type sessionLimitDenial struct{}

func (sessionLimitDenial) Error() string        { return "private detail must never escape" }
func (sessionLimitDenial) LocalAPICode() string { return "resource_limit" }

// F21-166: the capacity refusal names what is full: terminals for a terminal, commands for an exec (not the terminal ceiling).
func TestPeerStreamExplainsTheSessionAndExecLimits(t *testing.T) {
	for _, c := range []struct{ consumer, code, text string }{{"terminal", "terminal_session_limit_reached", "pb session close"}, {"exec", "exec_limit_reached", "as many commands as it accepts"}} {
		t.Run(c.consumer, func(t *testing.T) {
			socket := filepath.Join(localAPITestDir(t), "limit.sock")
			server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }), PeerStreams: peerStreamBrokerFunc(func(context.Context, Peer, PeerStreamRequest) (net.Conn, error) {
				return nil, sessionLimitDenial{}
			})})
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			done := make(chan error, 1)
			go func() { done <- server.Run(ctx) }()
			waitForSocket(t, socket)
			client, err := NewClient(socket, time.Second)
			if err != nil {
				t.Fatal(err)
			}
			request, err := NewPeerStreamRequest("machine_1", "environment_1", 1, c.consumer, "operation_limit", "credential", time.Now().Add(time.Minute), 1024, nil)
			if err != nil {
				t.Fatal(err)
			}
			_, err = client.OpenPeerStream(t.Context(), request)
			var remote *RemoteError
			if !errors.As(err, &remote) || remote.Code != c.code || !strings.Contains(remote.Message, c.text) || strings.Contains(remote.Message, "private detail") {
				t.Fatalf("session limit=%v", err)
			}
			cancel()
			<-done
		})
	}
}

func TestPeerStreamPreservesSafeEnvironmentLaunchDenial(t *testing.T) {
	socket := filepath.Join(localAPITestDir(t), "env.sock")
	server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }), PeerStreams: peerStreamBrokerFunc(func(context.Context, Peer, PeerStreamRequest) (net.Conn, error) {
		return nil, environmentLaunchDenial{}
	})})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	waitForSocket(t, socket)
	client, err := NewClient(socket, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	request, err := NewPendingPeerStreamRequest("machine_1", "environment_1", 1, "exec", "operation_env", time.Now().Add(time.Minute), 1024, nil)
	if err != nil {
		t.Fatal(err)
	}
	_, err = client.OpenPeerStream(t.Context(), request)
	var remote *RemoteError
	if !errors.As(err, &remote) || remote.Code != "environment_unavailable" || !strings.Contains(remote.Message, "ENV delivery") || strings.Contains(remote.Message, "private ENV") {
		t.Fatalf("launch denial=%v", err)
	}
	cancel()
	<-done
}

type terminalServiceUnavailable struct{}

func (terminalServiceUnavailable) Error() string            { return "private detail must never escape" }
func (terminalServiceUnavailable) LocalAPICode() string     { return "terminal_service_unavailable" }
func (terminalServiceUnavailable) TransportRetryable() bool { return true }

func TestPeerStreamServiceShutdownPreservesAuthoritativeFailures(t *testing.T) {
	for _, tc := range []struct {
		name, consumer, want string
		cause, failure       error
	}{
		{"terminal service stops", "terminal", "peer_transport_unavailable", errLocalServiceStopping, errors.Join(context.Canceled, errLocalServiceStopping)},
		{"reachable terminal service unavailable", "terminal", "terminal_service_unavailable", context.Canceled, terminalServiceUnavailable{}},
		{"exec service unavailable", "exec", "peer_transport_unavailable", context.Canceled, terminalServiceUnavailable{}},
		{"caller cancels", "terminal", "peer_stream_unavailable", context.Canceled, context.Canceled},
		{"inner refusal during stop", "terminal", "peer_stream_unavailable", errLocalServiceStopping, errors.Join(context.Canceled, errors.New("refused"))},
		{"exec uncertain stop", "exec", "peer_stream_unavailable", errLocalServiceStopping, errors.Join(context.Canceled, errLocalServiceStopping)},
	} {
		t.Run(tc.name, func(t *testing.T) {
			server, err := NewServer(ServerConfig{SocketPath: filepath.Join(localAPITestDir(t), "unused.sock"), OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }), PeerStreams: peerStreamBrokerFunc(func(context.Context, Peer, PeerStreamRequest) (net.Conn, error) { return nil, tc.failure })})
			if err != nil {
				t.Fatal(err)
			}
			value, err := NewPeerStreamRequest("machine_1", "environment_1", 2, tc.consumer, "operation_1", "credential", time.Now().Add(time.Minute), 1024, nil)
			if err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			ctx, cancel := context.WithCancelCause(t.Context())
			cancel(tc.cause)
			request := httptest.NewRequest(http.MethodPost, "/v1/peer-stream", bytes.NewReader(body)).WithContext(ctx)
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.peerStream(response, request, "request_1", Peer{UID: os.Geteuid(), GID: os.Getegid(), PID: os.Getpid()})
			var envelope struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if tc.want == "terminal_service_unavailable" && (!strings.Contains(response.Body.String(), "terminal service isn't responding") || strings.Contains(response.Body.String(), "private detail")) {
				t.Fatal("terminal service refusal lost its safe explanation")
			}
			if response.Code != 503 || envelope.Code != tc.want {
				t.Fatalf("status=%d code=%s", response.Code, envelope.Code)
			}
		})
	}
}

type inspectorFake struct{ got InspectorRequest }

func (f *inspectorFake) InspectorRequest(_ context.Context, _ Peer, request InspectorRequest) (InspectorResult, error) {
	f.got = request
	return InspectorResult{Status: 200, Payload: []byte(`{"records":[]}`)}, nil
}

// pb tunnel inspect must reach the machine through the daemon's native session, never by
// opening a second one from the CLI process.
func TestInspectorRequestGoesThroughTheDaemon(t *testing.T) {
	socket := filepath.Join(localAPITestDir(t), "inspector.sock")
	fake := &inspectorFake{}
	server, err := NewServer(ServerConfig{SocketPath: socket, OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }), InspectorRequests: fake})
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	done := make(chan error, 1)
	go func() { done <- server.Run(ctx) }()
	waitForSocket(t, socket)
	client, err := NewClient(socket, time.Second)
	if err != nil {
		t.Fatal(err)
	}
	result, err := client.InspectorRequest(t.Context(), InspectorRequest{Access: api.InspectorAccess{MachineID: "machine_1", ResourceKind: "tunnel", ResourceID: "tun_1", RouteID: "route_1"}, Grant: "grant-token", Method: "GET", Path: "/v1/inspector/records", Query: "limit=20"})
	if err != nil || result.Status != 200 || string(result.Payload) != `{"records":[]}` {
		t.Fatalf("result=%+v err=%v", result, err)
	}
	if fake.got.Access.MachineID != "machine_1" || fake.got.Query != "limit=20" || fake.got.Grant != "grant-token" {
		t.Fatalf("daemon received %+v", fake.got)
	}
	if _, err := client.InspectorRequest(t.Context(), InspectorRequest{Grant: "g", Method: "GET", Path: "/v1/other"}); !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("a non-inspector path was accepted: %v", err)
	}
	cancel()
	<-done
}

// X-43: a target that refuses the inspector grant is a 403 for the caller; only a transport failure is the 503.
func TestInspectorRefusedGrantIs403AndTransportFailureIs503(t *testing.T) {
	for _, tc := range []struct {
		name string
		err  error
		want int
		code string
	}{
		{"refused grant", PermissionFailure(errors.New("admission denied")), http.StatusForbidden, "permission_denied"},
		{"transport failure", errors.New("dial failed"), http.StatusServiceUnavailable, "inspector_unavailable"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			broker := InspectorBrokerFunc(func(context.Context, Peer, InspectorRequest) (InspectorResult, error) {
				return InspectorResult{}, tc.err
			})
			server, err := NewServer(ServerConfig{SocketPath: filepath.Join(localAPITestDir(t), "unused.sock"), OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }), InspectorRequests: broker})
			if err != nil {
				t.Fatal(err)
			}
			body, _ := json.Marshal(InspectorRequest{Access: api.InspectorAccess{MachineID: "machine_1", ResourceKind: "tunnel", ResourceID: "tun_1", RouteID: "route_1"}, Grant: "g", Method: "GET", Path: "/v1/inspector/records"})
			request := httptest.NewRequest(http.MethodPost, "/v1/inspector", bytes.NewReader(body))
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.inspectorRequest(response, request, "request_1", Peer{UID: os.Geteuid(), GID: os.Getegid(), PID: os.Getpid()})
			var envelope struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil || response.Code != tc.want || envelope.Code != tc.code {
				t.Fatalf("status=%d code=%q err=%v", response.Code, envelope.Code, err)
			}
		})
	}
}

// A peer stream that fails on a machine the control plane has just revoked says the machine is signed
// out (pb: "session is no longer valid"), not that the target is unreachable (C036).
func TestPeerStreamFailureOnASignedOutMachineSaysAuthenticationRequired(t *testing.T) {
	for _, scenario := range []struct{ signedOut, rejectedCredential bool }{{true, false}, {false, false}, {false, true}} {
		signedOut := scenario.signedOut
		server, err := NewServer(ServerConfig{SocketPath: filepath.Join(localAPITestDir(t), "unused.sock"), OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(),
			Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }),
			PeerStreams: peerStreamBrokerFunc(func(context.Context, Peer, PeerStreamRequest) (net.Conn, error) {
				if scenario.rejectedCredential {
					return nil, api.ErrUnauthenticated
				}
				return nil, errors.New("no descriptor")
			}),
			SignedOut: func(context.Context) bool { return signedOut }})
		if err != nil {
			t.Fatal(err)
		}
		value, err := NewPeerStreamRequest("machine_1", "environment_1", 2, "exec", "operation_1", "credential", time.Now().Add(time.Minute), 1024, nil)
		if err != nil {
			t.Fatal(err)
		}
		body, _ := json.Marshal(value)
		request := httptest.NewRequest(http.MethodPost, "/v1/peer-stream", bytes.NewReader(body))
		request.Header.Set("Content-Type", "application/json")
		response := httptest.NewRecorder()
		server.peerStream(response, request, "request_1", Peer{UID: os.Geteuid(), GID: os.Getegid(), PID: os.Getpid()})
		var envelope struct {
			Code string `json:"code"`
		}
		if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
			t.Fatal(err)
		}
		want, status := "peer_stream_unavailable", 503
		if signedOut || scenario.rejectedCredential {
			want, status = AuthenticationRequiredCode, 401
		}
		if response.Code != status || envelope.Code != want {
			t.Fatalf("signed out=%v: status=%d code=%s", signedOut, response.Code, envelope.Code)
		}
	}
}

// httpServer.Close can cancel a request with plain Canceled before the service
// context's errLocalServiceStopping reaches it; the service cause must still win.
func TestPeerStreamServiceStopCauseWinsOverCloseCancel(t *testing.T) {
	for _, stopping := range []bool{true, false} {
		t.Run(fmt.Sprintf("service_stopping_%t", stopping), func(t *testing.T) {
			service, stopService := context.WithCancelCause(context.Background())
			defer stopService(nil)
			if stopping {
				stopService(errLocalServiceStopping)
			}
			ctx, cancel := context.WithCancelCause(context.WithValue(context.Background(), serviceContextKey{}, service))
			cancel(context.Canceled)
			want, code := error(context.Canceled), "peer_stream_unavailable"
			if stopping {
				want, code = errLocalServiceStopping, "peer_transport_unavailable"
			}
			if got := requestCause(ctx); got != want {
				t.Fatalf("requestCause=%v, want %v", got, want)
			}
			server, err := NewServer(ServerConfig{SocketPath: filepath.Join(localAPITestDir(t), "unused.sock"), OwnerUID: os.Geteuid(), OwnerGID: os.Getegid(), Source: snapshotSourceFunc(func(context.Context) (Snapshot, error) { return validSnapshot(), nil }), PeerStreams: peerStreamBrokerFunc(func(context.Context, Peer, PeerStreamRequest) (net.Conn, error) {
				return nil, errors.Join(context.Canceled, errLocalServiceStopping)
			})})
			if err != nil {
				t.Fatal(err)
			}
			value, err := NewPeerStreamRequest("machine_1", "environment_1", 2, "terminal", "operation_1", "credential", time.Now().Add(time.Minute), 1024, nil)
			if err != nil {
				t.Fatal(err)
			}
			body, err := json.Marshal(value)
			if err != nil {
				t.Fatal(err)
			}
			request := httptest.NewRequest(http.MethodPost, "/v1/peer-stream", bytes.NewReader(body)).WithContext(ctx)
			request.Header.Set("Content-Type", "application/json")
			response := httptest.NewRecorder()
			server.peerStream(response, request, "request_1", Peer{UID: os.Geteuid(), GID: os.Getegid(), PID: os.Getpid()})
			var envelope struct {
				Code string `json:"code"`
			}
			if err := json.Unmarshal(response.Body.Bytes(), &envelope); err != nil {
				t.Fatal(err)
			}
			if response.Code != 503 || envelope.Code != code {
				t.Fatalf("status=%d code=%s, want 503 %s", response.Code, envelope.Code, code)
			}
		})
	}
}
