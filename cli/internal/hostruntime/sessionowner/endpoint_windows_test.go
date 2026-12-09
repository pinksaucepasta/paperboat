package sessionowner

import (
	"testing"
	"time"

	"github.com/Microsoft/go-winio"
)

// The status check asks whether the sessions pipe exists without connecting to it: the owner sees no client.
func TestEndpointServingDoesNotConnectToThePipe(t *testing.T) {
	path := `\\.\pipe\paperboat-sessions-test-` + time.Now().Format("150405.000000000")
	if endpointServing(path) {
		t.Fatal("a missing pipe was reported serving")
	}
	listener, err := winio.ListenPipe(path, nil)
	if err != nil {
		t.Fatal(err)
	}
	accepted := make(chan struct{}, 8)
	go func() {
		for {
			conn, err := listener.Accept()
			if err != nil {
				return
			}
			accepted <- struct{}{}
			_ = conn.Close()
		}
	}()
	for range 3 {
		if !endpointServing(path) {
			t.Fatal("a listening pipe was reported not serving")
		}
	}
	select {
	case <-accepted:
		t.Fatal("checking the pipe connected to it")
	case <-time.After(300 * time.Millisecond):
	}
	_ = listener.Close()
	if endpointServing(path) {
		t.Fatal("a closed pipe was reported serving")
	}
}
