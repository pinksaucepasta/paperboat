package managedssh

import (
	"bufio"
	"context"
	"errors"
	"io"
	"net"
	"net/netip"
	"testing"
	"time"

	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// testGuard is a machine guard: what its connections hold, and how it fails.
type testGuard struct {
	down, refuse error
	conns        int
	current      *testGuardConn
}

type testGuardConn struct {
	guard   *testGuard
	sources []netip.Addr
	broken  bool // the guard restarted: one failed request, then net.ErrClosed
	closed  bool
}

func (g *testGuard) connect(context.Context) (SourceGuard, error) {
	if g.down != nil {
		return nil, g.down
	}
	g.conns++
	conn := &testGuardConn{guard: g}
	return conn, nil
}

func (c *testGuardConn) SetSSHSources(_ context.Context, sources []netip.Addr) error {
	switch {
	case c.closed:
		return net.ErrClosed
	case c.broken:
		c.closed = true
		return io.EOF
	case c.guard.refuse != nil:
		return c.guard.refuse
	}
	c.sources, c.guard.current = sources, c
	return nil
}

func (c *testGuardConn) Close() error {
	c.closed, c.sources = true, nil
	return nil
}

func (g *testGuard) holds(sources ...netip.Addr) bool {
	if g.current == nil {
		return len(sources) == 0
	}
	if len(g.current.sources) != len(sources) {
		return false
	}
	for _, source := range sources {
		found := false
		for _, held := range g.current.sources {
			found = found || held == source
		}
		if !found {
			return false
		}
	}
	return true
}

// Nothing is asked for before the first session; then only the connected accounts' addresses are, until sourceLinger
// after their last session, also across a guard restart.
func TestSourceKeeperHoldsOnlyTheConnectedAccounts(t *testing.T) {
	guard := &testGuard{}
	k := NewSourceKeeper(guard.connect)
	k.watching = true // the test calls check itself
	alice, bob := wire.LoopbackSource("user_a"), wire.LoopbackSource("user_b")
	check := func(now time.Time) bool {
		t.Helper()
		done, err := k.check(now)
		if err != nil {
			t.Fatal(err)
		}
		return done
	}
	hold := func(source netip.Addr) func() {
		t.Helper()
		release, err := k.Hold(t.Context(), source)
		if err != nil {
			t.Fatal(err)
		}
		return release
	}
	if guard.conns != 0 {
		t.Fatal("the guard was asked before any session")
	}
	firstAlice, secondAlice, onlyBob := hold(alice), hold(alice), hold(bob)
	if !guard.holds(alice, bob) || guard.conns != 1 {
		t.Fatalf("held %v over %d connections", guard.current.sources, guard.conns)
	}
	firstAlice()
	firstAlice() // a second release counts once
	onlyBob()
	if check(time.Now()); !guard.holds(alice, bob) {
		t.Fatal("bob's address went at once, not after the linger")
	}
	if check(time.Now().Add(sourceLinger)); !guard.holds(alice) {
		t.Fatalf("held %v, want alice's alone: a session is open", guard.current.sources)
	}
	guard.current.broken = true
	if check(time.Now()); !guard.holds(alice) || guard.conns != 2 {
		t.Fatalf("after a guard restart: held %v over %d connections", guard.current.sources, guard.conns)
	}
	guard.refuse = errors.New("ifconfig failed")
	if _, err := k.Hold(t.Context(), bob); !errors.Is(err, guard.refuse) {
		t.Fatalf("refused address: %v", err)
	}
	guard.refuse = nil
	if check(time.Now()); !guard.holds(alice) {
		t.Fatalf("held %v after a refused request, want alice's", guard.current.sources)
	}
	secondAlice()
	if !check(time.Now().Add(sourceLinger)) || !guard.current.closed || k.guard != nil || k.watching {
		t.Fatal("the guard connection stayed open after the last session")
	}
}

// A guard that answers but cannot add the address ends the session with the reason and never connects from another
// address; without any guard sshd is reached as before, and the CA line follows (BridgeOnly).
func TestHostNeedsTheSourceAddressOnlyWhereAGuardAnswers(t *testing.T) {
	listener := loopbackListener(t)
	defer listener.Close()
	go echoConnections(listener)
	guard := &testGuard{}
	host, err := NewHost(HostConfig{ProbeTimeout: time.Second, DialTimeout: time.Second, Sources: NewSourceKeeper(guard.connect)})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := host.ReconcileTarget(t.Context(), 1, uint16(listener.Addr().(*net.TCPAddr).Port)); err != nil {
		t.Fatal(err)
	}
	serve := func() (net.Conn, chan error) {
		client, server := net.Pipe()
		ended := make(chan error, 1)
		go func() { defer server.Close(); _, err := host.Serve(t.Context(), 1, server); ended <- err }()
		return client, ended
	}

	guard.refuse = errors.New("ifconfig failed")
	if !host.BridgeOnly() {
		t.Fatal("a guard that answers must leave the CA line to the bridge's addresses")
	}
	client, ended := serve()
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
	client, ended = serve()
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
