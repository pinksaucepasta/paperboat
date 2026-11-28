package machineguard

import (
	"context"
	"testing"
)

func TestListTCPAsksForThePeerUserAndIsBounded(t *testing.T) {
	var asked uint32
	g := &guardServer{cfg: Config{TCPListeners: func(_ context.Context, uid uint32) ([]TCPListener, error) {
		asked = uid
		listeners := []TCPListener{}
		for port := 1; port <= maxTCPListeners+10; port++ {
			listeners = append(listeners, TCPListener{Port: uint16(port), Other: true})
		}
		return append(listeners, TCPListener{Port: 9000}, TCPListener{Port: 9000}), nil
	}}}
	got, err := g.listTCP(context.Background(), "501")
	if err != nil || asked != 501 || len(got) != maxTCPListeners || got[0] != (TCPListener{Port: 9000}) || got[1] != (TCPListener{Port: 1, Other: true}) {
		t.Fatalf("asked %d, %d listeners, %v", asked, len(got), err)
	}
	if _, err := g.listTCP(context.Background(), "S-1-5-18"); err == nil {
		t.Fatal("a caller without a uid was answered")
	}
	if _, err := (&guardServer{}).listTCP(context.Background(), "501"); err == nil {
		t.Fatal("a guard without a lister answered")
	}
}
