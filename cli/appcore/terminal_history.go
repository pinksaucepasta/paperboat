//go:build linux

package appcore

import (
	"bytes"
	"context"
	"fmt"
	"regexp"
	"strconv"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

// The output from before the app attached. The attach shows a screen and 200 lines above it; the machine keeps more
// (hostruntime/session/terminal_archive.go). Its pages are replayed into a second terminal that takes the first one's
// place: the pages end at a boundary, the visible screen there is painted over the replayed one, and the output
// delivered from that boundary on follows. The bytes for that second terminal are built here.
const (
	historyRawBytes  = 16 << 20
	historyLines     = 20_000
	historyHeldBytes = 8 << 20
	historyMarks     = 1 << 12
)

type historyPager interface {
	History(context.Context, uint64) (protocol.TerminalHistoryPage, error)
}

// outputMark says that the first offset bytes of the attachment's output end at sequence.
type outputMark struct{ offset, sequence uint64 }

type outputHistory struct {
	markMu   sync.Mutex // taken while the link is read
	produced uint64
	marks    []outputMark

	mu        sync.Mutex // orders what the app is given
	delivered uint64
	wanted    bool // a screen was reset and its history is not in yet
	loading   bool
	epoch     uint64 // counts resets: a load begun before one is dropped
	base      uint64 // delivered at the reset: where held starts
	held      []byte // delivered since the reset
	older     []byte // pages and screen, waiting for delivery to reach boundary
	boundary  uint64
}

// mark is told of every read of the link (resolver.TerminalTarget.OutputSink).
func (h *outputHistory) mark(n int, end uint64) {
	h.markMu.Lock()
	defer h.markMu.Unlock()
	h.produced += uint64(n)
	if end == 0 {
		return
	}
	if len(h.marks) == historyMarks {
		h.marks = append(h.marks[:0], h.marks[historyMarks/2:]...)
	}
	h.marks = append(h.marks, outputMark{h.produced, end})
}

// offsetOf is how many bytes of output come before sequence, once a read has reached it.
func (h *outputHistory) offsetOf(sequence uint64) (uint64, bool) {
	h.markMu.Lock()
	defer h.markMu.Unlock()
	for _, mark := range h.marks {
		if mark.sequence >= sequence {
			return mark.offset - min(mark.offset, mark.sequence-sequence), true
		}
	}
	return 0, false
}

// reset is a screen starting over: its history is loaded (again).
func (h *outputHistory) reset() {
	h.markMu.Lock()
	h.marks = h.marks[:0]
	h.markMu.Unlock()
	h.mu.Lock()
	defer h.mu.Unlock()
	h.epoch++
	h.wanted, h.loading = true, false
	h.base, h.held, h.older = h.delivered, nil, nil
}

// deliver gives the app output, in order with the history that replaces its terminal.
func (h *outputHistory) deliver(data []byte, show, replace func([]byte)) {
	h.mu.Lock()
	defer h.mu.Unlock()
	show(data)
	h.delivered += uint64(len(data))
	if !h.wanted {
		return
	}
	if len(h.held)+len(data) > historyHeldBytes {
		h.doneLocked() // a flood: what is on screen stays
		return
	}
	h.held = append(h.held, data...)
	h.applyLocked(replace)
}

func (h *outputHistory) doneLocked() {
	h.wanted, h.held, h.older = false, nil, nil
}

func (h *outputHistory) applyLocked(replace func([]byte)) {
	if h.older == nil {
		return
	}
	offset, ok := h.offsetOf(h.boundary)
	if !ok || offset > h.delivered {
		return
	}
	all := append(h.older, h.held[max(offset, h.base)-h.base:]...)
	h.doneLocked()
	replace(all)
}

// load fetches the pages over a new link; a failed one is tried again over the next.
func (h *outputHistory) load(ctx context.Context, pager historyPager, replace func([]byte)) {
	h.mu.Lock()
	if !h.wanted || h.loading || h.older != nil {
		h.mu.Unlock()
		return
	}
	h.loading = true
	epoch := h.epoch
	h.mu.Unlock()
	older, boundary, err := fetchHistory(ctx, pager)
	h.mu.Lock()
	defer h.mu.Unlock()
	if h.epoch != epoch || !h.wanted {
		return
	}
	h.loading = false
	switch {
	case err != nil:
	case older == nil:
		h.doneLocked()
	default:
		h.older, h.boundary = older, boundary
		h.applyLocked(replace)
	}
}

// fetchHistory reads pages, newest first, until there are no more or enough; nil bytes mean there is nothing older.
func fetchHistory(ctx context.Context, pager historyPager) ([]byte, uint64, error) {
	var chunks []protocol.TerminalHistoryChunk
	var screen []byte
	var boundary, before uint64
	for size, lines := 0, 0; size < historyRawBytes && lines < historyLines; {
		page, err := pager.History(ctx, before)
		if err != nil {
			return nil, 0, err
		}
		if before == 0 {
			boundary, screen = page.Boundary, page.Screen
		}
		for _, chunk := range page.Chunks {
			size += len(chunk.Data)
			lines += bytes.Count(chunk.Data, []byte{'\n'})
		}
		chunks = append(append([]protocol.TerminalHistoryChunk{}, page.Chunks...), chunks...)
		if page.NextBefore == 0 || before != 0 && page.NextBefore >= before {
			break
		}
		before = page.NextBefore
	}
	if len(chunks) == 0 || len(screen) == 0 {
		return nil, 0, nil
	}
	return replayHistory(chunks, screen), boundary, nil
}

var historySize = regexp.MustCompile(`^\x1b\[8;([1-9]\d{0,2});[1-9]\d{0,2}t`)

// historyNeutral takes back what a replay may have left on: an unfinished sequence, the other screen, modes and
// attributes (console/lib/terminal/history.ts has the same).
const historyNeutral = "\x18\x1b[?1049l\x1b[?47l\x1b[r\x1b[?6l\x1b[?7h\x1b[4l\x1b[0m\x1b(B\x0f\x1b>\x1b[?1l\x1b[?25h" +
	"\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1004l\x1b[?1006l\x1b[?1015l\x1b[?2004l"

// replayHistory is the output of the chunks, each at its size, then the screen painted over the visible rows.
func replayHistory(chunks []protocol.TerminalHistoryChunk, screen []byte) []byte {
	var out bytes.Buffer
	rows := int(chunks[len(chunks)-1].Rows)
	for i, chunk := range chunks {
		data := chunk.Data
		fmt.Fprintf(&out, "\x1b[8;%d;%dt", chunk.Rows, chunk.Columns)
		if i == 0 {
			out.WriteString(chunk.Modes)
			if chunk.Start > 0 { // the oldest output kept may begin inside a sequence or a line
				data = data[bytes.IndexByte(data, '\n')+1:]
			}
		}
		out.Write(data)
	}
	if head := historySize.FindSubmatch(screen); head != nil {
		rows, _ = strconv.Atoi(string(head[1]))
		out.Write(head[0])
		screen = screen[len(head[0]):]
	}
	out.WriteString(historyNeutral)
	// Row by row: erasing the whole screen at once may push it into the scrollback.
	for row := 1; row <= rows; row++ {
		fmt.Fprintf(&out, "\x1b[%d;1H\x1b[2K", row)
	}
	out.WriteString("\x1b[H")
	out.Write(screen)
	return out.Bytes()
}
