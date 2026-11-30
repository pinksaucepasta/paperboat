package mesh

import (
	"testing"

	"tailscale.com/types/key"
)

func TestDebugPeerPathWithoutEngine(t *testing.T) {
	var nilServer *Server
	if got := nilServer.DebugPeerPath(key.NewNode().Public()); got != "no engine" {
		t.Fatalf("nil server: %q", got)
	}
	if got := (&Server{}).DebugPeerPath(key.NewNode().Public()); got != "no engine" {
		t.Fatalf("unstarted server: %q", got)
	}
}
