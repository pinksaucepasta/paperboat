package runtimeattachment

import (
	"context"
	"net"
	"testing"
	"time"
)

func TestEdgeConnsCloseExceptClosesOnlyRemovedEdges(t *testing.T) {
	var conns EdgeConns
	open := func(host, edge string) (*edgeConn, net.Conn) {
		near, far := net.Pipe()
		conn := &edgeConn{Conn: near, host: host, edge: edge, owner: &conns}
		conns.add(conn)
		return conn, far
	}
	a, farA := open("m1.runtime", "192.0.2.1")
	b, farB := open("m1.runtime", "192.0.2.2")
	other, farOther := open("m2.runtime", "192.0.2.1")
	defer farA.Close()
	defer farB.Close()
	defer farOther.Close()
	if closed := conns.closeExcept("m1.runtime", []EdgeCandidate{{NodeID: "n2", Address: "192.0.2.2"}}); closed != 1 {
		t.Fatalf("closed = %d, want 1", closed)
	}
	if _, err := a.Write([]byte("x")); err == nil {
		t.Fatal("connection to the removed edge still writable")
	}
	go func() { buf := make([]byte, 1); _, _ = farB.Read(buf); _, _ = farOther.Read(buf) }()
	if _, err := b.Write([]byte("x")); err != nil {
		t.Fatalf("connection to a serving edge closed: %v", err)
	}
	if _, err := other.Write([]byte("x")); err != nil {
		t.Fatalf("other host's connection closed: %v", err)
	}
	if closed := conns.closeExcept("m1.runtime", nil); closed != 1 {
		t.Fatalf("closed = %d after a, want only b left", closed)
	}
}

func TestEdgeConnWriteIsBounded(t *testing.T) {
	near, far := net.Pipe() // nothing reads far: like an edge that stopped reading
	defer far.Close()
	conn := &edgeConn{Conn: near, host: "m1.runtime", edge: "192.0.2.1"}
	started := time.Now()
	if _, err := conn.Write([]byte("x")); err == nil {
		t.Fatal("write to a peer that never reads succeeded")
	}
	if spent := time.Since(started); spent < EdgeWriteTimeout-time.Second || spent > EdgeWriteTimeout+2*time.Second {
		t.Fatalf("write failed after %v, want about %v", spent, EdgeWriteTimeout)
	}
}

func TestOrderAvoidedTriesOtherEdgesFirst(t *testing.T) {
	edges := []EdgeCandidate{{NodeID: "a", Address: "192.0.2.1"}, {NodeID: "b", Address: "192.0.2.2"}, {NodeID: "c", Address: "192.0.2.3"}}
	got := OrderAvoided(WithAvoidEdges(context.Background(), []string{"192.0.2.1"}), edges)
	if got[0].NodeID != "b" || got[1].NodeID != "c" || got[2].NodeID != "a" {
		t.Fatalf("order = %+v", got)
	}
	if got := OrderAvoided(context.Background(), edges); got[0].NodeID != "a" {
		t.Fatalf("order without avoid = %+v", got)
	}
}

// A frozen edge's kernel keeps ACKing with a zero window, so the sender's buffer fills and write(2)
// blocks forever; HTTP/2's own ping needs that same write. The per-write deadline ends it anyway.
func TestEdgeConnBlockedKernelWriteFailsWithinTimeout(t *testing.T) {
	listener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer listener.Close()
	accepted := make(chan net.Conn, 1)
	go func() { conn, _ := listener.Accept(); accepted <- conn }() // accepted, never read
	raw, err := net.Dial("tcp", listener.Addr().String())
	if err != nil {
		t.Fatal(err)
	}
	peer := <-accepted
	defer peer.Close()
	conn := &edgeConn{Conn: raw, host: "m1.runtime", edge: "127.0.0.1"}
	defer conn.Close()
	chunk := make([]byte, 64<<10)
	var last time.Time
	for i := 0; i < 4096; i++ {
		last = time.Now()
		if _, err = conn.Write(chunk); err != nil {
			break
		}
	}
	if err == nil {
		t.Fatal("256 MB written to a peer that never reads")
	}
	if spent := time.Since(last); spent > EdgeWriteTimeout+2*time.Second {
		t.Fatalf("blocked write failed after %v, want within %v", spent, EdgeWriteTimeout)
	}
}
