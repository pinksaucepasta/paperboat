package tunnel

import (
	"reflect"
	"sync"

	"github.com/pinksaucepasta/paperboat/shared/terminaldetails"
)

// describedState keeps what the machine last said the session shows (its title, folder and program) and tells its
// observer of every change. One set late is told the current state at once.
type describedState struct {
	mu       sync.Mutex
	known    bool
	last     terminaldetails.Session
	observer func(terminaldetails.Session)
}

// report takes an event's texts; a machine is not trusted to keep them free of control and direction characters.
func (s *describedState) report(title, startedIn, directory, program string, status *terminaldetails.Status) {
	next := terminaldetails.Session{Title: terminaldetails.Text(title, 128), StartedIn: terminaldetails.Text(startedIn, 1024),
		CurrentDirectory: terminaldetails.Text(directory, 1024), ForegroundProcess: terminaldetails.Text(program, 128), Status: status.Clean()}
	s.mu.Lock()
	changed := !s.known || !reflect.DeepEqual(s.last, next)
	s.known, s.last = true, next
	observer := s.observer
	s.mu.Unlock()
	if changed && observer != nil {
		observer(next)
	}
}

func (s *describedState) observe(observer func(terminaldetails.Session)) {
	s.mu.Lock()
	s.observer = observer
	known, last := s.known, s.last
	s.mu.Unlock()
	if known {
		observer(last)
	}
}
