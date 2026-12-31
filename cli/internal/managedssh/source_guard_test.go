package managedssh

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"strconv"
	"testing"
	"time"

	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

type testSourceGuard struct {
	down, refuse error
	asked        []netip.Addr
	port         uint16
}

func (g *testSourceGuard) Available(context.Context) bool { return g.down == nil }
func (g *testSourceGuard) Socket(_ context.Context, source netip.Addr, port uint16) (func(context.Context) (net.Conn, error), error) {
	if err := errors.Join(g.down, g.refuse); err != nil {
		return nil, err
	}
	g.asked, g.port = append(g.asked, source), port
	return func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", net.JoinHostPort("127.0.0.1", strconv.Itoa(int(port))))
	}, nil
}

// Every session's connection comes from the guard, with its account's address. A guard that answers but fails ends the
// session with the reason and never connects from another address; without any guard sshd is reached as before, and the CA
// line follows (BridgeOnly).
func TestHostTakesItsSSHConnectionsFromTheGuard(t *testing.T) {
	listener := loopbackListener(t)
	defer listener.Close()
	go echoConnections(listener)
	guard := &testSourceGuard{}
	host, err := NewHost(HostConfig{ProbeTimeout: time.Second, DialTimeout: time.Second, Sources: guard,
		Audit: func(SessionEvent) error { return nil }})
	if err != nil {
		t.Fatal(err)
	}
	port := uint16(listener.Addr().(*net.TCPAddr).Port)
	if _, err := host.ReconcileTarget(t.Context(), 1, port); err != nil {
		t.Fatal(err)
	}
	serve := func(account string) (net.Conn, chan error) {
		client, server := net.Pipe()
		ended := make(chan error, 1)
		go func() {
			defer server.Close()
			_, err := host.Serve(WithPeer(t.Context(), Peer{AccountID: account, EndpointID: "session"}), 1, server)
			ended <- err
		}()
		return client, ended
	}
	echo := func(account string) {
		t.Helper()
		client, ended := serve(account)
		message := []byte("SSH-2.0-test\r\n")
		if _, err := client.Write(message); err != nil {
			t.Fatal(err)
		}
		got := make([]byte, len(message))
		if _, err := io.ReadFull(client, got); err != nil || string(got) != string(message) {
			t.Fatalf("echo %q: %v", got, err)
		}
		_ = client.Close()
		<-ended
	}
	echo("user_a")
	echo("user_b")
	if a, b := wire.LoopbackSource("user_a"), wire.LoopbackSource("user_b"); a == b || len(guard.asked) != 2 || guard.asked[0] != a || guard.asked[1] != b || guard.port != port {
		t.Fatalf("asked the guard for %v port %d, want %v and %v port %d", guard.asked, guard.port, a, b, port)
	}
	if !host.BridgeOnly() {
		t.Fatal("a guard that answers must leave the CA line to the bridge's addresses")
	}

	guard.refuse = errors.New("pfctl failed")
	client, ended := serve("user_a")
	var refused *RefusedError
	if err := ReadServerStart(bufio.NewReader(client)); !errors.As(err, &refused) || refused.Reason != RefusedUnavailable {
		t.Fatalf("client saw %v", err)
	}
	if err := <-ended; !errors.Is(err, ErrSSHSourceUnavailable) || !errors.Is(err, guard.refuse) {
		t.Fatalf("serve: %v", err)
	}
	_ = client.Close()

	guard.down = errors.New("no guard")
	if host.BridgeOnly() {
		t.Fatal("without a guard the bridge connects from 127.0.0.1, which the CA line has to accept")
	}
	echo("user_a")
}
