//go:build windows

package service

import (
	"testing"
	"time"

	"golang.org/x/sys/windows"
)

// The host child's "sessions" line reaches Sessions, so paperboatd starts the sessions process for it (its own
// start, logged to root\logs\sessions.log); a request while one is still waiting is dropped, not queued.
func TestSupervisorPipeCarriesTheHostChildsSessionsRequest(t *testing.T) {
	server, childEnd := covR3win09NamedPipePair(t)
	child := &UserChild{pipe: server, ready: make(chan struct{}), sessions: make(chan struct{}, 1)}
	t.Cleanup(func() {
		_ = windows.CloseHandle(childEnd)
		child.closePipe()
	})
	go child.readSupervisor()
	var written uint32
	if err := windows.WriteFile(childEnd, []byte("sessions\nsessions\nready\n"), &written, nil); err != nil {
		t.Fatal(err)
	}
	select {
	case <-child.Ready():
	case <-time.After(2 * time.Second):
		t.Fatal("the ready line after the requests was not seen")
	}
	select {
	case <-child.Sessions():
	default:
		t.Fatal("the sessions request was not delivered")
	}
	select {
	case <-child.Sessions():
		t.Fatal("a second request while one waited was queued")
	default:
	}
}
