// Package steps shows what an installation is doing: on a terminal one line per step, with a tick when it is done.
package steps

import (
	"context"
	"fmt"
	"io"
	"strings"
	"sync"

	"github.com/pinksaucepasta/paperboat/shared/selector"
)

// Screen writes to a terminal. A step stays open until something else is written.
type Screen struct {
	mu   sync.Mutex
	out  io.Writer
	open string
	last bool // the last screen is there: a step no longer leaves a line between its lines
}

func New(out io.Writer) *Screen { return &Screen{out: out} }

// Under is what a Screen writes to, or out itself: the terminal, when there is one.
func Under(out io.Writer) io.Writer {
	if s, ok := out.(*Screen); ok {
		return s.out
	}
	return out
}

// Say begins a step. Only a Screen ticks it; any other writer gets the line.
func Say(out io.Writer, step string) {
	s, ok := out.(*Screen)
	if !ok {
		fmt.Fprintln(out, step)
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.end(s.tick())
	s.open = step
	fmt.Fprint(s.out, "  "+step+" ...")
}

// Last says that the last screen begins.
func Last(out io.Writer) {
	if s, ok := out.(*Screen); ok {
		s.mu.Lock()
		defer s.mu.Unlock()
		s.end(s.tick())
		s.last = true
	}
}

// Close ends the open step, with a cross when it failed.
func (s *Screen) Close(failed bool) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if failed {
		s.last = false
		s.end("✗")
		return
	}
	s.end(s.tick())
}

func (s *Screen) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.end(s.tick())
	if s.last || strings.HasPrefix(string(p), "\n") {
		return s.out.Write(p)
	}
	text, end := strings.CutSuffix(string(p), "\n")
	text = "  " + strings.ReplaceAll(text, "\n", "\n  ")
	if end {
		text += "\n"
	}
	_, err := io.WriteString(s.out, text)
	return len(p), err
}

func (s *Screen) tick() string {
	return selector.Styled(s.out, selector.SuccessStyle(context.Background()), "✓")
}

func (s *Screen) end(mark string) {
	if s.open == "" {
		return
	}
	fmt.Fprint(s.out, "\r\x1b[K")
	if !s.last {
		fmt.Fprintln(s.out, mark+" "+s.open)
	}
	s.open = ""
}
