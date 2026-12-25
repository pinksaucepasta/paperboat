package runtimeattachment

import (
	"net"
	"testing"
	"time"
)

func TestEdgeConnWriteIsBounded(t *testing.T) {
	near, far := net.Pipe() // nothing reads far: like an edge that stopped reading
	defer far.Close()
	conn := edgeConn{near}
	started := time.Now()
	if _, err := conn.Write([]byte("x")); err == nil {
		t.Fatal("write to a peer that never reads succeeded")
	}
	if spent := time.Since(started); spent < EdgeWriteTimeout-time.Second || spent > EdgeWriteTimeout+2*time.Second {
		t.Fatalf("write failed after %v, want about %v", spent, EdgeWriteTimeout)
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
	conn := edgeConn{raw}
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
