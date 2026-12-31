package session

import (
	"context"
	"fmt"
	"io"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/shared/safego"

	xterm "github.com/gitpod-io/xterm-go"
)

// A program asks its terminal questions (which terminal, which colours, where the cursor is) and every attached window
// answers them. The program gets one answer to each: the first window's, because colours, version and keyboard are
// that window's own. When no window answers in time (none is open, or a phone sleeps), the host's own screen does.
const (
	answerWait       = time.Second
	maxOpenQuestions = 256
)

type terminalQuestion struct {
	kind   string // what its answer looks like, see answerKind
	due    time.Time
	answer string // the host's own; empty when only a window knows (colours, pixels)
}

// terminalQuestions are the running program's questions nobody has answered yet, oldest first.
type terminalQuestions struct {
	mu     sync.Mutex
	open   []terminalQuestion
	timing bool // a goroutine will answer what is due
	// ready are the host's answers to what it answers alone, at once and before all else: a program that asks for the
	// status protocol takes any other answer first as a no.
	ready   string
	written chan struct{} // closed once ready is with the program; nil while there is nothing to write
	writing sync.Mutex    // held from taking answers to having written them, so they keep their order
}

// reply has the host answer now, instead of any window. It never blocks: capture calls it with the session locked.
func (s *managedSession) reply(answers string) {
	q := &s.questions
	q.mu.Lock()
	defer q.mu.Unlock()
	if answers == "" || len(q.ready) >= maxStatusAnswers*len(statusAnswer) { // a program that reads none of them gets no more
		return
	}
	q.ready += answers
	if q.written == nil { // else the goroutine of the last one writes this too
		q.written = make(chan struct{})
		go s.writeReady()
	}
}

func (s *managedSession) writeReady() {
	defer safego.Report()
	q := &s.questions
	for {
		if live := s.liveProcess.Load(); live != nil {
			s.answerDue(live.process)
		}
		q.mu.Lock()
		if q.ready == "" || s.liveProcess.Load() == nil {
			q.ready = ""
			close(q.written)
			q.written = nil
			q.mu.Unlock()
			return
		}
		q.mu.Unlock()
	}
}

// afterReply waits, a moment at most, until what the host answers alone is written: a window's own answer goes after it.
func (q *terminalQuestions) afterReply(ctx context.Context) {
	q.mu.Lock()
	written := q.written
	q.mu.Unlock()
	if written == nil {
		return
	}
	ctx, cancel := context.WithTimeout(ctx, answerWait)
	defer cancel()
	select {
	case <-written:
	case <-ctx.Done():
	}
}

// watch notes every question the screen reads in the program's output, with the screen's own answer to it.
func (q *terminalQuestions) watch(screen *xterm.Terminal, windows func() int) {
	q.mu.Lock()
	q.open, q.ready = nil, "" // the program that asked is gone
	q.mu.Unlock()
	ask := func(kind string) {
		due := time.Now()
		if windows() > 0 {
			due = due.Add(answerWait)
		}
		q.mu.Lock()
		defer q.mu.Unlock()
		if len(q.open) == maxOpenQuestions {
			q.open = q.open[1:]
		}
		q.open = append(q.open, terminalQuestion{kind: kind, due: due})
	}
	csi := func(prefix byte, intermediates string, final byte, kinds map[int32]string) {
		screen.RegisterCsiHandler(xterm.FunctionIdentifier{Prefix: prefix, Intermediates: intermediates, Final: final}, func(params *xterm.Params) bool {
			if kind := kinds[max(params.Params[0], 0)]; kind != "" {
				ask(kind)
			}
			return false // the screen still handles it
		})
	}
	csi(0, "", 'c', map[int32]string{0: "?c"})
	csi('>', "", 'c', map[int32]string{0: ">c"})
	csi('=', "", 'c', map[int32]string{0: "!|"})
	csi('>', "", 'q', map[int32]string{0: ">|"})
	csi(0, "", 'n', map[int32]string{5: "n", 6: "R"})
	csi('?', "", 'n', map[int32]string{6: "?R"})
	csi('?', "", 'u', map[int32]string{0: "?u"})
	csi(0, "", 't', map[int32]string{14: "4t", 16: "6t", 18: "8t"})
	for prefix, mark := range map[byte]string{0: "", '?': "?"} {
		screen.RegisterCsiHandler(xterm.FunctionIdentifier{Prefix: prefix, Intermediates: "$", Final: 'p'}, func(params *xterm.Params) bool {
			ask(fmt.Sprintf("%s%dy", mark, params.Params[0]))
			return false
		})
	}
	for intermediate, kind := range map[string]string{"$": "$r", "+": "+r"} {
		screen.RegisterDcsHandler(xterm.FunctionIdentifier{Intermediates: intermediate, Final: 'q'}, xterm.NewDcsStringHandler(func(string, *xterm.Params) bool {
			ask(kind)
			return false
		}))
	}
	screen.RegisterOscHandler(4, xterm.NewOscStringHandler(func(data string) bool {
		pairs := strings.Split(data, ";")
		for i := 1; i < len(pairs); i += 2 {
			if pairs[i] == "?" {
				ask("]4;" + pairs[i-1])
			}
		}
		return false
	}))
	for colour := 10; colour <= 19; colour++ {
		screen.RegisterOscHandler(colour, xterm.NewOscStringHandler(func(data string) bool {
			for i, value := range strings.Split(data, ";") {
				if value == "?" {
					ask(fmt.Sprintf("]%d", colour+i))
				}
			}
			return false
		}))
	}
	screen.OnData(func(answer string) {
		q.mu.Lock()
		defer q.mu.Unlock()
		if last := len(q.open) - 1; last >= 0 && q.open[last].kind == answerKind(answer) {
			q.open[last].answer = answer
		}
	})
}

// take reports whether the program still waits for an answer of this kind, and ends that wait.
func (q *terminalQuestions) take(kind string) bool {
	q.mu.Lock()
	defer q.mu.Unlock()
	for i := range q.open {
		if q.open[i].kind == kind {
			q.open = append(q.open[:i], q.open[i+1:]...)
			return true
		}
	}
	return false
}

// due ends the wait of every question whose time is over and returns the host's answers to them.
func (q *terminalQuestions) due(now time.Time) (answers string) {
	q.mu.Lock()
	defer q.mu.Unlock()
	answers, q.ready = q.ready, ""
	for len(q.open) > 0 && !q.open[0].due.After(now) {
		answers += q.open[0].answer
		q.open = q.open[1:]
	}
	return answers
}

// next reports how long until the oldest question is due; the caller then owns answering it.
func (q *terminalQuestions) next(now time.Time) (time.Duration, bool) {
	q.mu.Lock()
	defer q.mu.Unlock()
	if q.timing || len(q.open) == 0 {
		return 0, false
	}
	q.timing = true
	return q.open[0].due.Sub(now), true
}

// answerInTime has the host answer what no window answers. It never blocks: capture calls it with the session locked.
func (s *managedSession) answerInTime(process PTYProcess) {
	wait, ok := s.questions.next(time.Now())
	if !ok {
		return
	}
	time.AfterFunc(wait, func() {
		defer safego.Report()
		s.answerDue(process)
		s.questions.mu.Lock()
		s.questions.timing = false
		s.questions.mu.Unlock()
		s.answerInTime(process)
	})
}

func (s *managedSession) answerDue(process PTYProcess) {
	defer safego.Report()
	s.questions.writing.Lock()
	defer s.questions.writing.Unlock()
	if answers := s.questions.due(time.Now()); answers != "" {
		s.answer(process, answers)
	}
}

// answer writes the host's answers unless the program ended or reads nothing.
func (s *managedSession) answer(process PTYProcess, answers string) {
	ctx, cancel := context.WithTimeout(context.Background(), answerWait)
	defer cancel()
	if pty.LockInput(ctx, &s.inputMu) != nil {
		return
	}
	defer s.inputMu.Unlock()
	if live := s.liveProcess.Load(); live != nil && live.process == process {
		_, _ = (contextInputWriter{ctx: ctx, writer: process}).Write([]byte(answers))
	}
}

var (
	oneAnswer = regexp.MustCompile(`\x1b\[[^@-~]*[@-~]|\x1b[P\]_][^\x07\x1b]*(?:\x07|\x1b\\)`)
	// shiftedF3 looks like a cursor position in the first row.
	shiftedF3 = regexp.MustCompile(`^\x1b\[1;[2-8]R$`)
)

// answerKind names the question an answer belongs to. It is empty for what a window sends without being asked: it lost
// focus, turned dark or light, changed its size, or is done with an image.
func answerKind(answer string) string {
	if len(answer) < 3 {
		return ""
	}
	body := answer[2:]
	switch answer[1] {
	case '[':
		final := body[len(body)-1:]
		number, _, _ := strings.Cut(body[:len(body)-1], ";")
		switch {
		case final == "O", number == "?997", number == "48":
			return ""
		case final == "y", final == "t":
			return number + final
		case strings.HasPrefix(number, "?"), strings.HasPrefix(number, ">"):
			return number[:1] + final
		}
		return final
	case ']':
		parts := strings.SplitN(body, ";", 3)
		if parts[0] == "4" && len(parts) > 1 {
			return "]4;" + parts[1]
		}
		return "]" + parts[0]
	case 'P':
		if body = strings.TrimLeft(body, "01"); len(body) > 1 {
			return body[:2]
		}
	}
	return ""
}

// firstAnswers writes what is left of a window's automatic answers once those the program no longer waits for are out.
type firstAnswers struct {
	contextInputWriter
	questions *terminalQuestions
}

func (w firstAnswers) Write(data []byte) (int, error) {
	var kept []byte
	for _, answer := range oneAnswer.FindAll(data, -1) {
		if kind := answerKind(string(answer)); kind == "" || w.questions.take(kind) || shiftedF3.Match(answer) {
			kept = append(kept, answer...)
		}
	}
	if len(kept) == 0 {
		return len(data), nil
	}
	if n, err := w.contextInputWriter.Write(kept); err != nil || n != len(kept) {
		return n, err
	}
	return len(data), nil
}

// inputWriter passes a person's input as it is, and of a window's automatic answers the first to each question.
func (s *managedSession) inputWriter(process contextInputWriter, byPerson bool) io.Writer {
	if byPerson {
		return process
	}
	return firstAnswers{process, &s.questions}
}
