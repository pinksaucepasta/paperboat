package datacarrier

import (
	"context"
	"net"
	"testing"
	"time"
)

// A stream cut has to be explainable from the edge's side too: an ended carrier says how it ended.
func TestServerSaysHowItEnded(t *testing.T) {
	for _, test := range []struct {
		want string
		end  func(server *Server, peer net.Conn, cancel context.CancelFunc)
	}{
		{"session_closed", func(_ *Server, peer net.Conn, _ context.CancelFunc) { _ = peer.Close() }},
		{"context_done", func(_ *Server, _ net.Conn, cancel context.CancelFunc) { cancel() }},
		{"closed_locally", func(server *Server, _ net.Conn, _ context.CancelFunc) { _ = server.Close() }},
	} {
		local, peer := net.Pipe()
		ctx, cancel := context.WithCancel(context.Background())
		server, err := NewServer(ctx, local, testCarrierConfig(4))
		if err != nil {
			t.Fatal(err)
		}
		if cause, _, _ := server.End(); cause != "" {
			t.Fatalf("an open carrier reports %q", cause)
		}
		test.end(server, peer, cancel)
		select {
		case <-server.Done():
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: carrier did not end", test.want)
		}
		if cause, cut, _ := server.End(); cause != test.want || cut != 0 {
			t.Errorf("ended with %q (%d streams cut), want %q", cause, cut, test.want)
		}
		cancel()
		_ = peer.Close()
		_ = server.Close()
	}
}
