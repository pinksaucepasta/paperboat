package machineguard

import (
	"context"
	"errors"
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

func TestListTCPAdmitsOneScanPerUserAndStopsWaiting(t *testing.T) {
	started, finish := make(chan struct{}), make(chan struct{})
	g := &guardServer{cfg: Config{TCPListeners: func(_ context.Context, uid uint32) ([]TCPListener, error) {
		if uid == 501 {
			close(started)
			<-finish
		}
		return nil, nil
	}}}
	first := make(chan error, 1)
	go func() { _, err := g.listTCP(context.Background(), "501"); first <- err }()
	<-started
	if _, err := g.listTCP(context.Background(), "501"); err == nil {
		t.Fatal("a second scan of the same user was queued")
	}
	canceled, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err := g.listTCP(canceled, "502"); !errors.Is(err, context.Canceled) {
		t.Fatalf("a canceled caller waited: %v", err)
	}
	close(finish)
	if err := <-first; err != nil {
		t.Fatal(err)
	}
	if _, err := g.listTCP(context.Background(), "502"); err != nil {
		t.Fatal(err)
	}
}
