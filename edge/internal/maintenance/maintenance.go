// Package maintenance is what an edge knows about the server's maintenance mode. It is learned from the heartbeat's answer
// and kept on disk: an edge that restarts, or whose server is switched off afterwards, stays closed until a server answers
// normally again.
package maintenance

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log/slog"
	"os"
	"sync"

	shared "github.com/pinksaucepasta/paperboat/shared/maintenance"
)

// State is safe for concurrent use. Its nil is "off".
type State struct {
	path string

	mu       sync.Mutex
	on       bool
	serving  context.Context // ends when maintenance goes on
	stop     context.CancelFunc
	onChange []func()
}

// Open reads what the last process stored at path.
func Open(path string) (*State, error) {
	s := &State{path: path}
	s.serving, s.stop = context.WithCancel(context.Background())
	_, err := os.Stat(path)
	if errors.Is(err, fs.ErrNotExist) {
		return s, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read the maintenance state: %w", err)
	}
	s.on = true
	s.stop()
	return s, nil
}

// OnChange registers f, which runs after every change. Register before the edge starts.
func (s *State) OnChange(f func()) { s.onChange = append(s.onChange, f) }

func (s *State) On() bool {
	if s == nil {
		return false
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.on
}

// Answered takes in a server's answer to this node: a refusal for maintenance closes the edge, any other answer of a working
// server opens it. A failure in between (a proxy without a server, a server error) changes nothing.
func (s *State) Answered(status int, body []byte) {
	if s == nil {
		return
	}
	if _, on := shared.FromResponse(status, body); on {
		s.set(true)
	} else if status < 500 {
		s.set(false)
	}
}

func (s *State) set(on bool) {
	s.mu.Lock()
	if s.on == on {
		s.mu.Unlock()
		return
	}
	s.on = on
	if on {
		s.stop()
	} else {
		s.serving, s.stop = context.WithCancel(context.Background())
	}
	err := s.store(on)
	s.mu.Unlock()
	if on {
		slog.Warn("maintenance is on: this edge shows the maintenance page and closes its tunnels")
	} else {
		slog.Info("maintenance ended: this edge serves again")
	}
	if err != nil {
		slog.Error("the maintenance state could not be stored; a restart forgets it", "error", err)
	}
	for _, f := range s.onChange {
		f()
	}
}

func (s *State) store(on bool) error {
	if !on {
		if err := os.Remove(s.path); !errors.Is(err, fs.ErrNotExist) {
			return err
		}
		return nil
	}
	return os.WriteFile(s.path, nil, 0o600) // that it exists is all that is read
}

// Serving returns ctx, ended also while maintenance is on. The returned function must be called.
func (s *State) Serving(ctx context.Context) (context.Context, context.CancelFunc) {
	ctx, cancel := context.WithCancel(ctx)
	if s == nil {
		return ctx, cancel
	}
	s.mu.Lock()
	serving := s.serving
	s.mu.Unlock()
	if serving.Err() != nil {
		cancel() // AfterFunc would end it a moment later
	}
	unhook := context.AfterFunc(serving, cancel)
	return ctx, func() { unhook(); cancel() }
}
