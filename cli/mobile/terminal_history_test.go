//go:build linux

package mobile

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"testing"

	xterm "github.com/gitpod-io/xterm-go"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

type pages func(before uint64) (protocol.TerminalHistoryPage, error)

func (p pages) History(_ context.Context, before uint64) (protocol.TerminalHistoryPage, error) {
	return p(before)
}

// The bytes the app builds give the terminal of one that saw everything: no line twice, none missing, whether the
// boundary is where the attach was or output went on while the pages loaded.
func TestHistoryReplacesTheTerminalWithoutADoubledOrLostLine(t *testing.T) {
	var all strings.Builder
	for i := 1; i <= 300; i++ {
		fmt.Fprintf(&all, "line %d\r\n", i)
	}
	text := all.String()
	lines := func(data []byte) string {
		screen := xterm.New(xterm.WithCols(40), xterm.WithRows(6), xterm.WithScrollback(1000))
		_, _ = screen.Write(data)
		var out []string
		buffer := screen.Buffer()
		for i := 0; i < buffer.Lines.Length(); i++ {
			out = append(out, buffer.Lines.Get(i).TranslateToString(true, 0, -1))
		}
		return strings.TrimRight(strings.Join(out, "\n"), "\n")
	}
	attach, boundary, end := len(text)/2, len(text)*3/4, len(text)
	visible := func(upTo int) []byte {
		screen := xterm.New(xterm.WithCols(40), xterm.WithRows(6), xterm.WithScrollback(1000))
		_, _ = screen.Write([]byte(text[:upTo]))
		rows := strings.Split(strings.TrimSuffix(text[:upTo], "\r\n"), "\r\n")
		last := rows[len(rows)-5:]
		return []byte("\x1b[8;6;40t" + strings.Join(last, "\r\n") + "\r\n")
	}
	chunk := func(start, stop int) protocol.TerminalHistoryChunk {
		return protocol.TerminalHistoryChunk{Start: uint64(start), End: uint64(stop), Columns: 40, Rows: 6, Data: []byte(text[start:stop])}
	}
	for name, at := range map[string]int{"at the attach": attach, "after more output": boundary} {
		var h outputHistory
		var shown, replaced []byte
		// Output goes to whichever terminal is there.
		show := func(data []byte) {
			if replaced == nil {
				shown = append(shown, data...)
			} else {
				replaced = append(replaced, data...)
			}
		}
		replace := func(data []byte) { replaced = append([]byte(nil), data...) }
		h.reset()
		checkpoint := []byte("a screen that is not the output")
		h.mark(len(checkpoint), uint64(attach))
		h.deliver(checkpoint, show, replace)
		h.load(context.Background(), pages(func(before uint64) (protocol.TerminalHistoryPage, error) {
			if before == 0 {
				return protocol.TerminalHistoryPage{Boundary: uint64(at), Screen: visible(at), Chunks: []protocol.TerminalHistoryChunk{chunk(at/2, at)}, NextBefore: uint64(at / 2)}, nil
			}
			return protocol.TerminalHistoryPage{Chunks: []protocol.TerminalHistoryChunk{chunk(0, at/2)}}, nil
		}), replace)
		for from := attach; from < end; from += 700 {
			piece := []byte(text[from:min(from+700, end)])
			h.mark(len(piece), uint64(from+len(piece)))
			h.deliver(piece, show, replace)
		}
		if replaced == nil {
			t.Fatalf("%s: the terminal was not replaced", name)
		}
		h.deliver([]byte("$ "), show, func([]byte) { t.Fatalf("%s: replaced twice", name) })
		if got, want := lines(replaced), lines([]byte(text+"$ ")); got != want {
			t.Fatalf("%s:\n%s\nwant\n%s", name, got, want)
		}
	}
}

func TestRefusedOrEmptyHistoryLeavesTheTerminal(t *testing.T) {
	for name, pager := range map[string]pages{
		"refused": func(uint64) (protocol.TerminalHistoryPage, error) {
			return protocol.TerminalHistoryPage{}, errors.New("not the owner")
		},
		"nothing older": func(uint64) (protocol.TerminalHistoryPage, error) { return protocol.TerminalHistoryPage{}, nil },
	} {
		var h outputHistory
		h.reset()
		h.load(context.Background(), pager, func([]byte) { t.Errorf("%s: replaced", name) })
		h.deliver([]byte("x"), func([]byte) {}, func([]byte) { t.Errorf("%s: replaced", name) })
	}
}
