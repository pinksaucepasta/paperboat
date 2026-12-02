package daemoncmd

import (
	"context"
	"net"
	"net/netip"
	"sync/atomic"
	"testing"
	"time"
)

// acceptLoopClient counts the accept loops of this test's coordinator only: a process-wide goroutine count also
// sees the loops other tests in the package leave behind (14 instead of 6 on a Windows pool host).
type acceptLoopClient struct {
	*countingLimitsClient
	accepting atomic.Int64
}

func (c *acceptLoopClient) AcquireMachine(ctx context.Context, a, b, d string, ip netip.Addr, n int) (net.Listener, netip.Addr, error) {
	listener, ip, err := c.countingLimitsClient.AcquireMachine(ctx, a, b, d, ip, n)
	return &acceptCounter{Listener: listener, accepting: &c.accepting}, ip, err
}

type acceptCounter struct {
	net.Listener
	accepting *atomic.Int64
}

func (l *acceptCounter) Accept() (net.Conn, error) {
	l.accepting.Add(1)
	defer l.accepting.Add(-1)
	return l.Listener.Accept()
}

func waitForServeRoutes(t *testing.T, client *acceptLoopClient, want int, step string) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for client.accepting.Load() != int64(want) {
		if time.Now().After(deadline) {
			t.Fatalf("%s: %d accept loops, want %d", step, client.accepting.Load(), want)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// Machines and ports that leave a snapshot (gone, offline, no longer exported) must end their accept loop: the
// audit of a canary daemon showed serveRoute goroutines going from 94 to 113 in 20 minutes, and this proves the
// count follows the snapshot over many add/remove cycles.
func TestCoordinatorEndsEveryAcceptLoopWhenARouteLeavesTheSnapshot(t *testing.T) {
	client := &acceptLoopClient{countingLimitsClient: &countingLimitsClient{coordinatorNameClient: &coordinatorNameClient{}}}
	c := startLimitsCoordinator(t, client)
	revision := uint64(0)
	const cycles, window = 25, 3
	for i := range cycles {
		revision++
		// Three machines, two ports each; every cycle drops the oldest machine and adds a new one.
		if err := c.reconcileSnapshot(t.Context(), limitPeers(i+window, 22, 80)[i:], revision); err != nil {
			t.Fatal(err)
		}
		waitForServeRoutes(t, client, window*2, "rotating machines")
	}
	revision++
	if err := c.reconcileSnapshot(t.Context(), limitPeers(cycles+window, 22)[cycles:], revision); err != nil {
		t.Fatal(err)
	}
	waitForServeRoutes(t, client, window, "one port withdrawn")
	revision++
	offline := limitPeers(cycles+window, 22)[cycles:]
	for _, peer := range offline {
		peer.Online = false
	}
	if err := c.reconcileSnapshot(t.Context(), offline, revision); err != nil {
		t.Fatal(err)
	}
	waitForServeRoutes(t, client, 0, "every machine offline")
}
