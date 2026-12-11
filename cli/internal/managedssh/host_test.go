package managedssh

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"testing"
	"time"
)

func TestHostReconcilesAndServesGenerationFencedTarget(t *testing.T) {
	listener := loopbackListener(t)
	defer listener.Close()
	go echoConnections(listener)
	port := uint16(listener.Addr().(*net.TCPAddr).Port)
	const sourceA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	const sourceB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"
	host, err := NewHost(HostConfig{ProbeTimeout: time.Second, DialTimeout: time.Second})
	if err != nil {
		t.Fatal(err)
	}
	if err := host.CheckSourceRetirement(sourceA); !errors.Is(err, ErrSSHHostStale) {
		t.Fatalf("retired source without a published current identity: %v", err)
	}
	target, err := host.ReconcileSourceTarget(context.Background(), 3, port, sourceA)
	if err != nil || target.Generation != 3 || target.SourceSHA256 != sourceA || target.Port != port || target.Readiness.Target.Port != port {
		t.Fatalf("target=%+v error=%v", target, err)
	}
	if _, err := host.ReconcileSourceTarget(context.Background(), 3, port, "not-a-source-hash"); !errors.Is(err, ErrSSHHostInvalid) {
		t.Fatalf("invalid source generation: %v", err)
	}
	if replay, err := host.ReconcileSourceTarget(context.Background(), 3, port, sourceA); err != nil || replay != target {
		t.Fatalf("replay=%+v error=%v", replay, err)
	}
	if _, err := host.ReconcileSourceTarget(context.Background(), 3, port, sourceB); !errors.Is(err, ErrSSHHostStale) {
		t.Fatalf("same epoch changed source: %v", err)
	}
	if _, err := host.ReconcileTarget(context.Background(), 2, port); !errors.Is(err, ErrSSHHostStale) {
		t.Fatalf("stale reconcile error=%v", err)
	}
	client, server := net.Pipe()
	result := make(chan error, 1)
	go func() {
		_, err := host.Serve(context.Background(), 3, server)
		result <- err
	}()
	message := []byte("SSH-2.0-paperboat-test\r\n")
	if _, err := client.Write(message); err != nil {
		t.Fatal(err)
	}
	got := make([]byte, len(message))
	if _, err := io.ReadFull(client, got); err != nil || string(got) != string(message) {
		t.Fatalf("echo=%q error=%v", got, err)
	}
	if err := host.Retire(); !errors.Is(err, ErrSSHSessionsOpen) {
		t.Fatalf("retire active connection: %v", err)
	}
	if err := host.CheckSourceRetirement(sourceA); !errors.Is(err, ErrSSHHostStale) {
		t.Fatalf("retire current source with active connection: %v", err)
	}
	if _, err := host.ReconcileSourceTarget(context.Background(), 4, port, sourceA); err != nil {
		t.Fatal(err)
	}
	if err := host.CheckSourceRetirement(sourceA); !errors.Is(err, ErrSSHHostStale) {
		t.Fatalf("same source on newer worker epoch was retireable: %v", err)
	}
	// The accepted bridge keeps its original socket after an epoch publication.
	if _, err := client.Write(message); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(client, got); err != nil || string(got) != string(message) {
		t.Fatalf("echo after target change=%q error=%v", got, err)
	}
	if _, err := host.Serve(context.Background(), 3, pipeStream(t)); !errors.Is(err, ErrSSHHostStale) {
		t.Fatalf("admit old target after publication: %v", err)
	}
	_ = client.Close()
	if err := <-result; err != nil {
		t.Fatal(err)
	}
	if err := host.CheckSourceRetirement(sourceA); !errors.Is(err, ErrSSHHostStale) {
		t.Fatalf("current source became retireable after old epoch closed: %v", err)
	}

	// A distinct new source may publish while an old-source connection remains
	// alive, but its source slot cannot retire until that accepted bridge exits.
	left2, right2 := net.Pipe()
	defer left2.Close()
	result2 := make(chan error, 1)
	go func() {
		_, err := host.Serve(context.Background(), 4, right2)
		result2 <- err
	}()
	if _, err := left2.Write(message); err != nil {
		t.Fatal(err)
	}
	got = make([]byte, len(message))
	if _, err := io.ReadFull(left2, got); err != nil || string(got) != string(message) {
		t.Fatalf("second source echo=%q error=%v", got, err)
	}
	if _, err := host.ReconcileSourceTarget(context.Background(), 5, port, sourceB); err != nil {
		t.Fatal(err)
	}
	if err := host.CheckSourceRetirement(sourceA); !errors.Is(err, ErrSSHSessionsOpen) {
		t.Fatalf("old source with live connection: %v", err)
	}
	if _, err := left2.Write(message); err != nil {
		t.Fatal(err)
	}
	got = make([]byte, len(message))
	if _, err := io.ReadFull(left2, got); err != nil || string(got) != string(message) {
		t.Fatalf("accepted old-source bridge after source publication=%q error=%v", got, err)
	}
	_ = left2.Close()
	if err := <-result2; err != nil {
		t.Fatal(err)
	}
	if err := host.CheckSourceRetirement(sourceA); err != nil {
		t.Fatalf("closed old source: %v", err)
	}
	if err := host.CheckSourceRetirement(sourceB); !errors.Is(err, ErrSSHHostStale) {
		t.Fatalf("current source retirement: %v", err)
	}
	if err := host.Retire(); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Serve(context.Background(), 5, pipeStream(t)); !errors.Is(err, ErrSSHHostStale) {
		t.Fatalf("retired carrier serve error=%v", err)
	}
	if _, ok := host.Target(); ok {
		t.Fatal("retired carrier advertises an accepting target")
	}
	if _, err := host.ReconcileTarget(context.Background(), 6, port); !errors.Is(err, ErrSSHHostStale) {
		t.Fatalf("retired carrier target publication: %v", err)
	}
	if err := host.ResumeAdmissions(); err != nil {
		t.Fatal(err)
	}
	if target, ok := host.Target(); !ok || target.Generation != 5 || target.SourceSHA256 != sourceB {
		t.Fatalf("resumed target=%+v ready=%v", target, ok)
	}
}

// Disable cuts open sessions and fences new ones until Enable.
func TestHostDisableEndsOpenSessions(t *testing.T) {
	listener := loopbackListener(t)
	defer listener.Close()
	go echoConnections(listener)
	port := uint16(listener.Addr().(*net.TCPAddr).Port)
	host, _ := NewHost(HostConfig{ProbeTimeout: time.Second, DialTimeout: time.Second})
	if _, err := host.ReconcileTarget(context.Background(), 1, port); err != nil {
		t.Fatal(err)
	}
	firstClient, firstServer := net.Pipe()
	defer firstClient.Close()
	firstDone := make(chan error, 1)
	go func() { _, err := host.Serve(context.Background(), 1, firstServer); firstDone <- err }()
	deadline := time.Now().Add(time.Second)
	for host.OpenStreams() != 1 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	secondClient, secondServer := net.Pipe()
	defer secondClient.Close()
	defer secondServer.Close()
	disableCtx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	if err := host.Disable(disableCtx); err != nil {
		t.Fatal(err)
	}
	if err := <-firstDone; !errors.Is(err, context.Canceled) {
		t.Fatalf("revoked bridge result: %v", err)
	}
	if _, ok := host.Target(); ok {
		t.Fatal("disabled SSH still advertises a target")
	}
	if err := host.ResumeAdmissions(); err != nil {
		t.Fatal(err)
	}
	if _, err := host.Serve(context.Background(), 1, secondServer); !errors.Is(err, ErrSSHHostStale) {
		t.Fatalf("update rollback bypassed disabled policy: %v", err)
	}
	if err := host.Retire(); err != nil {
		t.Fatal(err)
	}
	if err := host.Enable(); err != nil {
		t.Fatal(err)
	}
	if _, ok := host.Target(); ok {
		t.Fatal("policy enable bypassed native retirement fence")
	}
	if err := host.ResumeAdmissions(); err != nil {
		t.Fatal(err)
	}
	if target, ok := host.Target(); !ok || target.Generation != 1 {
		t.Fatalf("reenabled target=%+v ready=%v", target, ok)
	}
}

// Disable while a bridge is still dialing sshd (before the bridge owns the stream) ends that stream within
// closeRefusalWait: it waited for the explicit refusal's full write bound (1 s) on a client that does not read, which
// failed TestHostDisableEndsOpenSessions' 1 s Disable budget on a slow macOS runner.
func TestHostDisableDuringDialIsNotHeldByAClientThatDoesNotRead(t *testing.T) {
	listener := loopbackListener(t)
	defer listener.Close()
	go echoConnections(listener)
	host, _ := NewHost(HostConfig{ProbeTimeout: time.Second, DialTimeout: 10 * time.Second})
	if _, err := host.ReconcileTarget(context.Background(), 1, uint16(listener.Addr().(*net.TCPAddr).Port)); err != nil {
		t.Fatal(err)
	}
	dialing := make(chan struct{})
	defer overrideDialSSHD(func(ctx context.Context, _ string) (net.Conn, error) {
		close(dialing)
		<-ctx.Done()
		return nil, ctx.Err()
	})()
	client, server := net.Pipe()
	defer client.Close()
	done := make(chan error, 1)
	go func() { _, err := host.Serve(context.Background(), 1, server); done <- err }()
	<-dialing
	started := time.Now()
	if err := host.Disable(t.Context()); err != nil {
		t.Fatal(err)
	}
	if elapsed := time.Since(started); elapsed >= refusalWait {
		t.Fatalf("Disable took %v behind a client that does not read, want under %v", elapsed, refusalWait)
	}
	if err := <-done; !errors.Is(err, context.Canceled) {
		t.Fatalf("revoked bridge result: %v", err)
	}
}

func loopbackListener(t *testing.T) net.Listener {
	t.Helper()
	listener, err := net.Listen("tcp4", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	return listener
}

func echoConnections(listener net.Listener) {
	for {
		connection, err := listener.Accept()
		if err != nil {
			return
		}
		go func() {
			_, _ = io.Copy(connection, connection)
			_ = connection.Close()
		}()
	}
}

func pipeStream(t *testing.T) io.ReadWriteCloser {
	t.Helper()
	left, right := net.Pipe()
	t.Cleanup(func() { _ = left.Close(); _ = right.Close() })
	return left
}

// Revoking user A's session refuses A's next stream and ends A's open session, while user B on the same machine
// keeps working: one user's revocation touches no one else.
func TestHostSetRevokedRefusesOnlyTheRevokedSession(t *testing.T) {
	listener := loopbackListener(t)
	defer listener.Close()
	go echoConnections(listener)
	port := uint16(listener.Addr().(*net.TCPAddr).Port)
	host, _ := NewHost(HostConfig{ProbeTimeout: time.Second, DialTimeout: time.Second})
	if _, err := host.ReconcileTarget(context.Background(), 1, port); err != nil {
		t.Fatal(err)
	}
	userA := WithPeer(context.Background(), Peer{AccountID: "user_a", EndpointID: "session_a"})
	userB := WithPeer(context.Background(), Peer{AccountID: "user_b", EndpointID: "session_b"})
	serve := func(ctx context.Context) (net.Conn, chan error) {
		client, server := net.Pipe()
		done := make(chan error, 1)
		go func() { _, err := host.Serve(ctx, 1, server); done <- err }()
		return client, done
	}
	openA, doneA := serve(userA)
	defer openA.Close()
	openB, doneB := serve(userB)
	defer openB.Close()
	deadline := time.Now().Add(time.Second)
	for host.OpenStreams() != 2 && time.Now().Before(deadline) {
		time.Sleep(time.Millisecond)
	}
	host.SetRevoked([]string{"paperboat:user_a:session_a:machine_1", "not-a-key-id"})
	select {
	case err := <-doneA:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("A's open session ended with %v", err)
		}
	case <-time.After(time.Second):
		t.Fatal("A's open session did not end on revocation")
	}
	if _, err := openB.Write([]byte("b")); err != nil {
		t.Fatalf("B's open session ended with A's revocation: %v", err)
	}
	echo := make([]byte, 1)
	if _, err := io.ReadFull(openB, echo); err != nil || echo[0] != 'b' {
		t.Fatalf("B's session stopped echoing: %v", err)
	}
	refusedA, doneNewA := serve(userA)
	defer refusedA.Close()
	go io.Copy(io.Discard, refusedA)
	if err := <-doneNewA; !errors.Is(err, ErrSSHAccessRevoked) {
		t.Fatalf("A's new stream after revocation: %v", err)
	}
	newB, _ := serve(userB)
	defer newB.Close()
	if _, err := newB.Write([]byte("n")); err != nil {
		t.Fatal(err)
	}
	if _, err := io.ReadFull(newB, echo); err != nil || echo[0] != 'n' {
		t.Fatalf("B's new stream was refused: %v", err)
	}
	host.SetRevoked(nil)
	if _, ok := host.revoked[revokedPeer{"user_a", "session_a"}]; ok {
		t.Fatal("an emptied revoked list kept A refused")
	}
	_ = doneB
}

// While no administrator trusted an account (Windows), pb ssh reads one line naming the command, not sshd's refusal.
func TestHostRefusesWithTheTrustCommandWhileTheOwnerIsUntrusted(t *testing.T) {
	listener := loopbackListener(t)
	defer listener.Close()
	go echoConnections(listener)
	host, _ := NewHost(HostConfig{ProbeTimeout: time.Second, DialTimeout: time.Second})
	if _, err := host.ReconcileTarget(context.Background(), 1, uint16(listener.Addr().(*net.TCPAddr).Port)); err != nil {
		t.Fatal(err)
	}
	host.SetOwnerUntrusted(true)
	client, server := net.Pipe()
	defer client.Close()
	done := make(chan error, 1)
	go func() { _, err := host.Serve(context.Background(), 1, server); done <- err }()
	err := ReadServerStart(bufio.NewReader(client))
	if err == nil || err.Error() != "SSH to this Windows machine needs its Paperboat user to sign in there once: run `pb login` on that computer" {
		t.Fatalf("client read %v", err)
	}
	if err := <-done; !errors.Is(err, ErrSSHOwnerUntrusted) {
		t.Fatalf("serve: %v", err)
	}
	host.SetOwnerUntrusted(false)
	client, server = net.Pipe()
	defer client.Close()
	go func() { _, _ = host.Serve(context.Background(), 1, server) }()
	if _, err := client.Write([]byte("x")); err != nil {
		t.Fatalf("a trusted owner's stream: %v", err)
	}
}
