package main

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	xterm "github.com/gitpod-io/xterm-go"

	"github.com/pinksaucepasta/paperboat/cli/internal/tunnel"
	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
	"github.com/pinksaucepasta/paperboat/shared/safego"
)

const (
	// mcpScreenHistory is how many lines above the screen an agent's own copy of a terminal keeps.
	mcpScreenHistory = 2000
	// mcpScreenQuiet is how long a terminal must write nothing to count as done with what was typed.
	mcpScreenQuiet = time.Second
	// mcpScreenSilent is how long to wait for a terminal that writes nothing at all.
	mcpScreenSilent = 3 * time.Second
	// mcpScreenLook spaces the looks for a text while output keeps coming.
	mcpScreenLook = 100 * time.Millisecond
)

// mcpScreen is an agent's own copy of a terminal: it draws the output like any terminal does, so a full-screen program
// reads as the person sees it. It has the terminal's size and never sends one.
type mcpScreen struct {
	conn tunnel.Conn

	mu      sync.Mutex
	term    *xterm.Terminal
	changed chan struct{} // closed and replaced at every output and at the end
	outputs int
	last    time.Time
	answers bool // answer the program's questions to its terminal: only while nobody else can be attached
	ended   bool
	exit    int
	lost    error // the connection broke; the terminal itself may go on
	mark    mcpMark
}

func newMCPScreen(conn tunnel.Conn, columns, rows int, answers bool) *mcpScreen {
	s := &mcpScreen{conn: conn, changed: make(chan struct{}), answers: answers,
		term: xterm.New(xterm.WithCols(columns), xterm.WithRows(rows), xterm.WithScrollback(mcpScreenHistory),
			xterm.WithWindowOptions(xterm.WindowOptions{SetWinSizeChars: true}))}
	// The host sends every new size in the output (session.applyWindowSizeLocked).
	s.term.RegisterCsiHandler(xterm.FunctionIdentifier{Final: 't'}, func(params *xterm.Params) bool {
		if params.Length != 3 || params.Params[0] != 8 {
			return false
		}
		if rows, columns := int(params.Params[1]), int(params.Params[2]); rows > 0 && rows <= 1000 && columns > 0 && columns <= 1000 {
			s.term.Resize(columns, rows)
		}
		return true
	})
	s.term.OnData(func(answer string) {
		if s.answers {
			go func() { _, _ = conn.Write([]byte(answer)) }()
		}
	})
	s.mark = s.markLocked()
	go s.draw()
	return s
}

func (s *mcpScreen) draw() {
	defer safego.Report()
	buffer := make([]byte, 32<<10)
	for {
		n, err := s.conn.Read(buffer)
		var exit int
		var lost error
		if err != nil {
			exit, lost = s.conn.Wait()
		}
		s.mu.Lock()
		if n > 0 {
			_, _ = s.term.Write(buffer[:n])
			s.outputs++
			s.last = time.Now()
		}
		if err != nil {
			s.ended, s.exit, s.lost = true, exit, lost
		}
		close(s.changed)
		s.changed = make(chan struct{})
		s.mu.Unlock()
		if err != nil {
			return
		}
	}
}

// mcpMark is a place in a terminal's output: what comes after it is new.
type mcpMark struct {
	line    *xterm.Marker
	above   []string // the screen above the place: a program that redraws it has changed more than what follows
	tail    []string
	outputs int
}

func (s *mcpScreen) markLocked() mcpMark {
	buffer := s.term.NormalBuffer()
	first, _ := buffer.GetWrappedRangeForLine(min(buffer.YBase+buffer.Y, buffer.Lines.Length()-1))
	return mcpMark{line: buffer.AddMarker(first), above: mcpRawRows(buffer, max(0, first-s.term.Rows()), first),
		tail: mcpLines(buffer, first, buffer.Lines.Length()), outputs: s.outputs}
}

// markRead moves the place the next "new" answer starts from to here.
func (s *mcpScreen) markRead() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.mark.line.Dispose()
	s.mark = s.markLocked()
}

// sinceLocked is the output after a mark. It is the whole screen (screen is true) when that is the only true answer: a
// full-screen program, or a program that redrew what was above the mark.
func (s *mcpScreen) sinceLocked(mark mcpMark) (lines []string, screen bool) {
	if s.term.IsAltBufferActive() {
		return s.screenLocked(), true
	}
	buffer := s.term.NormalBuffer()
	if mark.line.IsDisposed {
		return s.screenLocked(), true
	}
	above := mcpRawRows(buffer, max(0, mark.line.Line-len(mark.above)), mark.line.Line)
	if !slices.Equal(above, mark.above[len(mark.above)-len(above):]) {
		return s.screenLocked(), true
	}
	lines = mcpLines(buffer, mark.line.Line, buffer.Lines.Length())
	if slices.Equal(lines, mark.tail) {
		return nil, false
	}
	return lines, false
}

func (s *mcpScreen) screenLocked() []string {
	buffer := s.term.Buffer()
	lines := mcpLines(buffer, buffer.YBase, buffer.YBase+s.term.Rows())
	if s.term.IsAltBufferActive() { // full-screen programs pad their rows to the edge
		for i, line := range lines {
			lines[i] = strings.TrimRight(line, " ")
		}
	}
	return lines
}

func mcpRawRows(buffer *xterm.Buffer, from, to int) []string {
	rows := make([]string, 0, to-from)
	for y := from; y < to; y++ {
		rows = append(rows, buffer.TranslateBufferLineToString(y, true, 0, -1))
	}
	return rows
}

// mcpVisible is a row as the person sees it: cells a program marked invisible (SGR 8) are blank.
func mcpVisible(line *xterm.BufferLine, trimRight bool) string {
	end := line.Len
	if trimRight {
		end = line.GetTrimmedLength()
	}
	var text strings.Builder
	var cell xterm.CellData
	for x := 0; x < end; {
		width := max(1, line.LoadCell(x, &cell).GetWidth())
		if cell.IsInvisible() != 0 {
			text.WriteString(strings.Repeat(" ", width))
		} else {
			text.WriteString(line.TranslateToString(false, x, x+1))
		}
		x += width
	}
	return text.String()
}

// mcpLines is rows [from, to) as an agent may read them: lines the terminal wrapped are whole again, blank lines at the
// end are gone, and secrets are hidden. A full-screen program breaks long lines itself; where rows filled to the edge
// hold a secret together that neither shows alone, they are answered as one line without it.
func mcpLines(buffer *xterm.Buffer, from, to int) []string {
	var out []string
	for y := from; y < to; {
		var pieces []string // lines that run on into each other
		for first := true; y < to; first = false {
			line := buffer.Lines.Get(y)
			if line == nil {
				y++
				break
			}
			if !first && !line.IsWrapped {
				if previous := buffer.Lines.Get(y - 1); previous.GetTrimmedLength() < buffer.Cols() {
					break
				}
			}
			runsOn := y+1 < to && buffer.Lines.Get(y+1) != nil && buffer.Lines.Get(y+1).IsWrapped
			text := mcpVisible(line, !runsOn)
			if !first && line.IsWrapped {
				pieces[len(pieces)-1] += text
			} else {
				pieces = append(pieces, text)
			}
			y++
		}
		clean := make([]string, len(pieces))
		for i, piece := range pieces {
			clean[i] = mcpcatalog.Clean(piece)
		}
		if whole := mcpcatalog.Clean(strings.Join(pieces, "")); len(pieces) > 1 && whole != strings.Join(clean, "") {
			clean = []string{whole}
		}
		out = append(out, clean...)
	}
	for len(out) > 0 && strings.TrimSpace(out[len(out)-1]) == "" {
		out = out[:len(out)-1]
	}
	return out
}

// mcpNewest is the end of lines that fits limit bytes, and how many lines were left out before it.
func mcpNewest(lines []string, limit int) (string, int) {
	first, size := len(lines), 0
	for first > 0 && size+len(lines[first-1])+1 <= limit {
		first--
		size += len(lines[first]) + 1
	}
	if first == len(lines) && first > 0 { // one line longer than the limit
		last := lines[first-1]
		last = last[len(last)-limit:]
		for len(last) > 0 && !utf8.RuneStart(last[0]) {
			last = last[1:]
		}
		return last, first - 1
	}
	return strings.Join(lines[first:], "\n"), first
}

// wait returns when look finds what it wants, when nothing more comes (quiet; only without look), when the terminal
// ends, or after limit, and says which. A flood is looked at only every mcpScreenLook.
func (s *mcpScreen) wait(ctx context.Context, limit time.Duration, look func() bool) string {
	started := time.Now()
	deadline := started.Add(limit)
	s.mu.Lock()
	before := s.outputs
	s.mu.Unlock()
	for {
		s.mu.Lock()
		found := look != nil && look()
		ended, changed, outputs, last := s.ended, s.changed, s.outputs, s.last
		s.mu.Unlock()
		now := time.Now()
		next := deadline
		if look == nil {
			quiet := started.Add(mcpScreenSilent)
			if outputs > before {
				quiet = last.Add(mcpScreenQuiet)
			}
			if !now.Before(quiet) {
				return "quiet"
			}
			if quiet.Before(next) {
				next = quiet
			}
		}
		switch {
		case found:
			return "found"
		case ended:
			return "ended"
		case !now.Before(deadline) || ctx.Err() != nil:
			return "time"
		}
		timer := time.NewTimer(time.Until(next))
		select {
		case <-changed:
			select { // let more of the same output arrive before the next look
			case <-time.After(min(mcpScreenLook, time.Until(deadline))):
			case <-ctx.Done():
			}
		case <-timer.C:
		case <-ctx.Done():
		}
		timer.Stop()
	}
}

// write sends input. A program that does not read keeps the call only for a while.
func (s *mcpScreen) write(ctx context.Context, input string) error {
	sent := make(chan error, 1)
	go func() { _, err := s.conn.Write([]byte(input)); sent <- err }()
	select {
	case err := <-sent:
		if err != nil {
			return fmt.Errorf("the keys did not reach the terminal: %w", err)
		}
		return nil
	case <-time.After(mcpInputWait):
		return errors.New("the machine did not confirm the keys in time; look with session_read before you type them again")
	case <-ctx.Done():
		return ctx.Err()
	}
}

// mcpKeyNames are the keys with a name; ctrl+ and alt+ keys are made by mcpKey.
var mcpKeyNames = map[string]string{"enter": "\r", "return": "\r", "tab": "\t", "shift+tab": "\x1b[Z", "escape": "\x1b", "esc": "\x1b", "space": " ",
	"backspace": "\x7f", "delete": "\x1b[3~", "insert": "\x1b[2~", "page_up": "\x1b[5~", "page_down": "\x1b[6~",
	"f1": "\x1bOP", "f2": "\x1bOQ", "f3": "\x1bOR", "f4": "\x1bOS", "f5": "\x1b[15~", "f6": "\x1b[17~", "f7": "\x1b[18~", "f8": "\x1b[19~",
	"f9": "\x1b[20~", "f10": "\x1b[21~", "f11": "\x1b[23~", "f12": "\x1b[24~"}

var mcpCursorKeys = map[string]string{"up": "A", "down": "B", "right": "C", "left": "D", "home": "H", "end": "F"}

// mcpKey is what a terminal sends for a named key; application is the cursor key mode the program asked for.
func mcpKey(name string, application bool) (string, error) {
	key := strings.ToLower(strings.TrimSpace(name))
	key = strings.ReplaceAll(strings.ReplaceAll(key, "ctrl-", "ctrl+"), "alt-", "alt+")
	key = strings.ReplaceAll(strings.ReplaceAll(key, "shift-", "shift+"), "page-", "page_")
	if sequence, ok := mcpKeyNames[key]; ok {
		return sequence, nil
	}
	if final, ok := mcpCursorKeys[key]; ok {
		if application {
			return "\x1bO" + final, nil
		}
		return "\x1b[" + final, nil
	}
	if letter, ok := strings.CutPrefix(key, "ctrl+"); ok {
		switch {
		case letter == "space":
			return "\x00", nil
		case len(letter) == 1 && (letter[0] >= 'a' && letter[0] <= 'z' || strings.Contains(`[\]^_`, letter)):
			return string(rune(letter[0] & 0x1f)), nil
		}
	}
	if rest, ok := strings.CutPrefix(key, "alt+"); ok {
		if utf8.RuneCountInString(rest) == 1 {
			return "\x1b" + rest, nil
		}
		if rest == "enter" || rest == "backspace" {
			return "\x1b" + mcpKeyNames[rest], nil
		}
	}
	return "", fmt.Errorf("there is no key %q. Keys are enter, tab, shift+tab, escape, space, backspace, delete, insert, up, down, left, right, home, end, page_up, page_down, f1 to f12, ctrl+ and a letter, alt+ and a character", name)
}

// mcpTyped is text as a person would type or paste it. Several lines go as one paste when the program can take one, so
// a shell or an editor does not act on each line by itself.
func mcpTyped(text string, pasteMode bool) (string, error) {
	text = strings.ReplaceAll(text, "\r\n", "\n")
	if strings.ContainsFunc(text, func(r rune) bool { return r < 0x20 && r != '\n' && r != '\t' || r == 0x7f }) {
		return "", errors.New("text holds a control character; name such keys in keys, e.g. ctrl+c or escape")
	}
	lines := strings.Contains(text, "\n")
	text = strings.ReplaceAll(text, "\n", "\r")
	if lines && pasteMode {
		text = "\x1b[200~" + text + "\x1b[201~"
	}
	return text, nil
}
