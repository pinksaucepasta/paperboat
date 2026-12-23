package tunnel

import (
	"slices"
	"sync"

	wire "github.com/pinksaucepasta/paperboat/shared/recording"
)

// RecordingObserver is a terminal connection that reports its session's recording (REC): the recording's id, or ""
// while it is not recorded. A late observer is told the current state at once.
type RecordingObserver interface {
	ObserveRecording(func(recordingID string))
}

func recordingID(state *wire.State) string {
	if state == nil {
		return ""
	}
	return state.ID
}

// recordingState keeps the last REC state of one link and tells every observer of every change, in the order they
// registered. A link has more than one: the reconnect supervisor wrapped around it and the local API serving it.
type recordingState struct {
	mu        sync.Mutex
	known     bool
	id        string
	observers []func(string)
}

func (s *recordingState) report(id string) {
	s.mu.Lock()
	changed := !s.known || s.id != id
	s.known, s.id = true, id
	observers := slices.Clone(s.observers)
	s.mu.Unlock()
	if changed {
		for _, observer := range observers {
			observer(id)
		}
	}
}

func (s *recordingState) observe(observer func(string)) {
	s.mu.Lock()
	s.observers = append(s.observers, observer)
	known, id := s.known, s.id
	s.mu.Unlock()
	if known {
		observer(id)
	}
}
