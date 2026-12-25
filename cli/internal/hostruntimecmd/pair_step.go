package hostruntimecmd

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/cliout"
	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard"
	"github.com/pinksaucepasta/paperboat/shared/selector"
	"golang.org/x/term"
)

// pairStep is one pair step line, matching the curl installer's steps (cli/tools/install.sh step_*):
//   - on a terminal, spin shows "  [⠙] <text> (12s)" (braille frames on a UTF-8 locale, | / - \ otherwise) and
//     the elapsed seconds, and end
//     replaces it with "  [ok] <text> (Ns)" or "  [failed] <text> (Ns)";
//   - off a terminal, the plain line is printed at once, spin adds "  still waiting (Ns)" every 5 s (well under the 10 s a person reads as hung), and end
//     prints "  ok (Ns)" or "  failed (Ns)". No control characters.
//
// spin must come only after any approval prompt has returned. Nothing else may write to the terminal between
// spin and end; stopOnWrite leaves the plain line first so helper output can follow.
type pairStep struct {
	w        io.Writer
	text     string
	tty      bool
	color    bool // colour the mark (set by newPairStep from the writer; NO_COLOR and pipes stay plain)
	started  time.Time
	frames   []string
	every    time.Duration // non-terminal "still waiting" interval
	frame    time.Duration
	mu       sync.Mutex // serializes frames with helper output written through stopOnWrite
	stop     chan struct{}
	done     chan struct{}
	stopOnce sync.Once
	settled  bool
}

// Frames and locale rule are the TUI's (selector), so every pb spinner looks the same.
var (
	spinnerFramesFor = selector.SpinnerFrames
)

// StartWaitStep shows a live step line on w (a spinner with elapsed seconds on a terminal, "still waiting"
// lines otherwise) until the returned function is called with the outcome. pb login uses it for its approval
// wait so the curl installer never looks frozen.
func StartWaitStep(w io.Writer, text string) func(ok bool) {
	step := newPairStep(w, text)
	step.spin()
	return step.end
}

// StartUpdateStep is a pb update step: a spinner on a terminal (note printed above it, so the live line stays
// short), otherwise one plain line and nothing more. yield leaves the step line as it is, so a password prompt
// can follow; end does nothing after it.
func StartUpdateStep(w io.Writer, text, note string) (end func(ok bool), yield func()) {
	if !writerIsTerminal(w) {
		fmt.Fprintln(w, strings.TrimSpace(text+" "+note))
		return func(bool) {}, func() {}
	}
	if note != "" {
		fmt.Fprintln(w, note)
	}
	step := newPairStep(w, text)
	step.spin()
	return step.end, step.plain
}

func newPairStep(w io.Writer, text string) *pairStep {
	step := newPairStepFor(w, text, writerIsTerminal(w))
	step.color = step.tty && os.Getenv("NO_COLOR") == ""
	return step
}

// terminalReporter is a writer that knows whether its output reaches a terminal (TerminalTee).
type terminalReporter interface{ IsTerminal() bool }

func writerIsTerminal(w io.Writer) bool {
	if os.Getenv("TERM") == "dumb" {
		return false
	}
	switch value := w.(type) {
	case terminalReporter:
		return value.IsTerminal()
	case *os.File:
		return term.IsTerminal(int(value.Fd()))
	}
	return false
}

// TerminalTee writes to terminal and to copy (a failure tail, say) and reports whether terminal is a terminal, so a
// pair step through it still spins (G-33: pb login's bootstrap wrote through a MultiWriter and every step fell back to
// "still waiting" lines on a console).
func TerminalTee(terminal, copy io.Writer) io.Writer {
	return terminalTee{Writer: io.MultiWriter(terminal, copy), tty: writerIsTerminal(terminal)}
}

type terminalTee struct {
	io.Writer
	tty bool
}

func (t terminalTee) IsTerminal() bool { return t.tty }

func newPairStepFor(w io.Writer, text string, tty bool) *pairStep {
	if !tty {
		fmt.Fprintln(w, text)
	}
	return &pairStep{w: w, text: text, tty: tty, started: time.Now(), frames: spinnerFramesFor(os.Getenv), every: 5 * time.Second, frame: 100 * time.Millisecond}
}

func (s *pairStep) elapsed() int { return int(time.Since(s.started) / time.Second) }

// label is the step text without its trailing ellipsis, for the "(Ns)" suffix.
func (s *pairStep) label() string { return strings.TrimSuffix(s.text, "...") }

// spin starts the progress output; a no-op once started or settled.
func (s *pairStep) spin() {
	if s.stop != nil || s.settled {
		return
	}
	s.stop, s.done = make(chan struct{}), make(chan struct{})
	interval := s.every
	if s.tty {
		interval = s.frame
	}
	go func() {
		defer close(s.done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for i := 0; ; i++ {
			s.mu.Lock()
			if s.tty {
				fmt.Fprintf(s.w, "\r\x1b[2K  [%s] %s (%ds)", s.frames[i%len(s.frames)], s.label(), s.elapsed())
			} else if i > 0 {
				fmt.Fprintf(s.w, "  still waiting (%ds)\n", s.elapsed())
			}
			s.mu.Unlock()
			select {
			case <-s.stop:
				return
			case <-ticker.C:
			}
		}
	}()
}

// end stops the progress output and leaves the finished line; later calls do nothing.
func (s *pairStep) end(ok bool) {
	if ok {
		s.finish(cliout.OK)
		return
	}
	s.finish(cliout.Fail)
}

// endPending ends with "pending" when the step is left pending (its message follows), else with ok.
func (s *pairStep) endPending(pending bool) {
	if pending {
		s.finish(cliout.Pending)
		return
	}
	s.finish(cliout.OK)
}

// plain stops the progress output and leaves the plain line, so a prompt or other output can follow; spin
// and end do nothing afterwards.
func (s *pairStep) plain() { s.finish(plainEnd) }

// plainEnd leaves the step line as it is, without a mark.
const plainEnd cliout.Kind = -1

func (s *pairStep) finish(kind cliout.Kind) {
	s.stopOnce.Do(func() {
		if s.stop != nil {
			close(s.stop)
			<-s.done
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		s.settled = true
		switch {
		case s.tty && kind == plainEnd:
			fmt.Fprintf(s.w, "\r\x1b[2K%s\n", s.text)
		case s.tty:
			fmt.Fprintf(s.w, "\r\x1b[2K  %s %s (%ds)\n", cliout.Mark(kind, s.color), s.label(), s.elapsed())
		case kind != plainEnd:
			fmt.Fprintf(s.w, "  %s (%ds)\n", cliout.Word[kind], s.elapsed())
		}
	})
}

// stopOnWrite returns w for helper output during the step. On a terminal each write first clears the spinner line,
// so the helper's lines (the certificate dialog notice, say) print above it and the spinner keeps going below
// (G-33: the first helper line used to stop the spinner, leaving 28 s of silence). Off a terminal it writes as is.
func (s *pairStep) stopOnWrite(w io.Writer) io.Writer {
	return writerFunc(func(p []byte) (int, error) {
		s.mu.Lock()
		defer s.mu.Unlock()
		if s.tty && s.stop != nil && !s.settled {
			fmt.Fprint(s.w, "\r\x1b[2K")
		}
		return w.Write(p)
	})
}

type writerFunc func([]byte) (int, error)

func (f writerFunc) Write(p []byte) (int, error) { return f(p) }

// The macOS certificate-dialog wait in machineguard shows the same live step as every other install wait.
// A dialog that was not approved leaves trust pending, never a failed install: it ends with a warning mark.
func init() {
	machineguard.TrustWaitStep = func(w io.Writer, text string) func(ok bool) {
		step := newPairStep(w, text)
		step.spin()
		return func(ok bool) {
			if ok {
				step.finish(cliout.OK)
			} else {
				step.finish(cliout.Warn)
			}
		}
	}
}

// Step is a live install or uninstall step for other packages: a spinner with elapsed seconds on a terminal
// ("still waiting" lines otherwise) that ends as [ok] or [failed].
type Step struct{ s *pairStep }

// StartStep starts a live step on w. privileged asks for any administrator password first, on its own clean line,
// so the spinner never draws over the prompt; without a terminal to ask on, the step stays a plain line.
func StartStep(ctx context.Context, w io.Writer, text string, privileged bool) *Step {
	step := newPairStep(w, text)
	if !privileged || !step.tty || authorizeAdministratorForStep(ctx) {
		step.spin()
	} else {
		step.plain()
	}
	return &Step{s: step}
}

// End stops the step with its outcome; later calls do nothing.
func (s *Step) End(ok bool) { s.s.end(ok) }

// Writer returns w for output during the step: on a terminal each write first clears the spinner line.
func (s *Step) Writer(w io.Writer) io.Writer { return s.s.stopOnWrite(w) }
