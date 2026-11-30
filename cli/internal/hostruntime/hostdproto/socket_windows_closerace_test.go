//go:build windows

package hostdproto

import (
	"context"
	"runtime"
	"sync"
	"testing"
	"time"

	winio "github.com/Microsoft/go-winio"
)

// A client that connects and drops at the moment the server stops must not hold the stop.
func TestWindowsNamedPipeStopsWhileClientsConnectAndDrop(t *testing.T) {
	config := windowsNativeSocketConfig(t)
	for round := 0; round < 40; round++ {
		config.SocketPath = windowsNativeSocketConfig(t).SocketPath
		server, err := NewServer(config)
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		done := make(chan error, 1)
		go func() { done <- server.Run(ctx) }()
		stopClients := make(chan struct{})
		var clients sync.WaitGroup
		for i := 0; i < 4; i++ {
			clients.Add(1)
			go func() {
				defer clients.Done()
				timeout := 50 * time.Millisecond
				for {
					select {
					case <-stopClients:
						return
					default:
					}
					if connection, err := winio.DialPipe(config.SocketPath, &timeout); err == nil {
						_ = connection.Close()
					}
				}
			}()
		}
		time.Sleep(time.Duration(5+round%7) * time.Millisecond)
		cancel()
		select {
		case <-done:
		case <-time.After(3 * time.Second):
			stack := make([]byte, 1<<20)
			stack = stack[:runtime.Stack(stack, true)]
			close(stopClients)
			clients.Wait()
			t.Fatalf("round %d: server did not stop while clients connected and dropped; goroutines:\n%s", round, stack)
		}
		close(stopClients)
		clients.Wait()
	}
}
