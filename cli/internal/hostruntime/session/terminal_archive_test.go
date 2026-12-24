package session

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"math/rand/v2"
	"slices"
	"testing"

	xterm "github.com/gitpod-io/xterm-go"
	"github.com/klauspost/compress/zstd"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/history"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
)

var archiveSize = pty.Dimensions{Columns: 80, Rows: 24}

// feed appends data in reads of the sizes a PTY gives, from sequence *at.
func feed(a *terminalArchive, at *uint64, data []byte) {
	for len(data) > 0 {
		n := min(len(data), 1+rand.IntN(history.PooledBufferSize))
		a.append(*at, data[:n], archiveSize, TerminalModes{})
		*at += uint64(n)
		data = data[n:]
	}
}

func noise(n int) []byte {
	data := make([]byte, n)
	for i := range data {
		data[i] = byte(rand.Uint32())
	}
	return data
}

// readAll pages backwards from the end, as a window does, and returns the bytes and where they start.
func readAll(t *testing.T, a *terminalArchive, end uint64, maxBytes int) ([]byte, uint64) {
	t.Helper()
	decoder, err := zstd.NewReader(nil, zstd.WithDecoderMaxMemory(1<<20))
	if err != nil {
		t.Fatal(err)
	}
	var all []byte
	for before := end; ; {
		chunks, next := a.page(before, maxBytes)
		unpacked := protocol.TerminalHistoryPage{Chunks: slices.Clone(chunks)}
		if err := unpacked.Unpack(); err != nil {
			t.Fatalf("a reader refuses the page of %d chunks before %d", len(chunks), before)
		}
		sent, err := json.Marshal(chunks)
		if err != nil || len(sent) > maxBytes {
			t.Fatalf("page of %d bytes as sent, asked %d, %v", len(sent), maxBytes, err)
		}
		for i := len(chunks) - 1; i >= 0; i-- {
			data, err := decoder.DecodeAll(chunks[i].Data, nil)
			if err != nil || chunks[i].End != before || chunks[i].End-chunks[i].Start != uint64(len(data)) || len(data) > archiveChunkBytes {
				t.Fatalf("chunk [%d,%d) before %d: %d bytes, %v", chunks[i].Start, chunks[i].End, before, len(data), err)
			}
			all, before = append(data, all...), chunks[i].Start
		}
		if next == 0 {
			return all, before
		}
		if next != before {
			t.Fatalf("next_before %d after chunks down to %d", next, before)
		}
	}
}

func TestArchivePagesCoverEveryByteOnce(t *testing.T) {
	a := &terminalArchive{budget: newArchiveBudget()}
	input := append(noise(300<<10), bytes.Repeat([]byte("a line of text\r\n"), 40000)...)
	at := uint64(0)
	feed(a, &at, input)
	a.seal()
	got, start := readAll(t, a, at, HistoryStructuredPageBytes)
	if start != 0 || !bytes.Equal(got, input) {
		t.Fatalf("got %d bytes from %d, want %d", len(got), start, len(input))
	}
}

// Every size change ends a chunk: thousands of tiny ones, whose JSON is far more than their bytes, still fit the frame.
func TestArchivePagesOfTinyChunksFitTheFrame(t *testing.T) {
	a := &terminalArchive{budget: newArchiveBudget()}
	all := TerminalModes{AlternateScreen: true, MouseClick: true, MouseDrag: true, MouseMotion: true, MouseURXVT: true, MouseSGR: true, FocusEvents: true, BracketedPaste: true}
	const start = 1 << 62 // long sequences, too
	at := uint64(start)
	for i := range 3000 {
		a.append(at, []byte("ab"), pty.Dimensions{Columns: 900 + uint16(i%2), Rows: 900}, all)
		at += 2
	}
	a.seal()
	if got, from := readAll(t, a, at, HistoryStructuredPageBytes); from != start || len(got) != 6000 {
		t.Fatalf("got %d bytes from %d", len(got), from)
	}
}

// Output that packs to almost nothing: a page is then full by what it unpacks to.
func TestArchivePagesOfRepeatedOutputAreAccepted(t *testing.T) {
	a := &terminalArchive{budget: newArchiveBudget()}
	input := bytes.Repeat([]byte("y\r\n"), protocol.TerminalHistoryPageMax)
	at := uint64(0)
	feed(a, &at, input)
	a.seal()
	if chunks, next := a.page(at, HistoryPageBytes); next == 0 || len(chunks) != protocol.TerminalHistoryPageMax/archiveChunkBytes {
		t.Fatalf("%d chunks, next %d", len(chunks), next)
	}
	got, start := readAll(t, a, at, HistoryPageBytes)
	if start != 0 || !bytes.Equal(got, input) {
		t.Fatalf("got %d bytes from %d, want %d", len(got), start, len(input))
	}
}

func TestArchiveIsBoundedPerSessionAndInTotalAndCleared(t *testing.T) {
	budget := newArchiveBudget()
	budget.session, budget.limit = 200<<10, 300<<10
	big, small := &terminalArchive{budget: budget}, &terminalArchive{budget: budget}
	bigInput, smallInput := noise(1<<20), noise(2*archiveChunkBytes)
	var bigAt, smallAt uint64
	feed(small, &smallAt, smallInput)
	feed(big, &bigAt, bigInput)
	big.seal()
	if big.bytes > budget.session || budget.total != big.bytes+small.bytes {
		t.Fatalf("big %d small %d total %d", big.bytes, small.bytes, budget.total)
	}
	// What is left is the newest.
	got, start := readAll(t, big, bigAt, HistoryPageBytes)
	if start == 0 || !bytes.Equal(got, bigInput[start:]) {
		t.Fatalf("kept %d bytes from %d", len(got), start)
	}
	// Over the total, the session with the most gives up its oldest chunk; the small one keeps everything.
	other := &terminalArchive{budget: budget}
	var otherAt uint64
	feed(other, &otherAt, noise(1<<20))
	other.seal()
	if budget.total > budget.limit || len(small.chunks) != 2 {
		t.Fatalf("total %d, small has %d chunks", budget.total, len(small.chunks))
	}
	big.clear()
	other.clear()
	if chunks, next := big.page(bigAt, HistoryPageBytes); len(chunks) != 0 || next != 0 || budget.total != small.bytes {
		t.Fatalf("after clear: %d chunks, next %d, total %d", len(chunks), next, budget.total)
	}
	// Output after a clear starts a new archive at its own sequence.
	feed(big, &bigAt, []byte("after"))
	big.seal()
	if got, start := readAll(t, big, bigAt, HistoryPageBytes); string(got) != "after" || start != bigAt-5 {
		t.Fatalf("after clear: %q from %d", got, start)
	}
}

func TestArchiveNotesSizeAndModesPerChunkAndCopiesWithoutAllocating(t *testing.T) {
	a := &terminalArchive{budget: newArchiveBudget()}
	a.append(0, []byte("one"), pty.Dimensions{Columns: 90, Rows: 20}, TerminalModes{AlternateScreen: true})
	a.seal()
	if chunk := a.chunks[0]; chunk.Columns != 90 || chunk.Rows != 20 || chunk.Modes != "\x1b[?1049h" {
		t.Fatalf("chunk %+v", chunk)
	}
	a.append(3, []byte("two"), archiveSize, TerminalModes{})
	a.append(6, []byte("three"), pty.Dimensions{Columns: 90, Rows: 20}, TerminalModes{})
	if len(a.chunks) != 2 || a.chunks[1].Columns != 80 || a.chunks[1].End != 6 {
		t.Fatalf("a size change does not end the chunk: %+v", a.chunks)
	}
	a.clear()
	at, data := uint64(3), []byte("0123456789")
	a.append(at, data, archiveSize, TerminalModes{}) // the buffer is allocated once
	at += 10
	if n := testing.AllocsPerRun(1000, func() { a.append(at, data, archiveSize, TerminalModes{}); at += 10 }); n != 0 {
		t.Fatalf("%v allocations per read", n)
	}
}

// The console's join test (console/lib/terminal/history.test.ts) replays these same bytes: what a window is given for a
// terminal that printed, resized and ran a full screen program. Regenerate with -run Golden -v after a change.
func TestArchiveGoldenScreenForTheConsole(t *testing.T) {
	screen := xterm.New(xterm.WithCols(40), xterm.WithRows(6), xterm.WithScrollback(browserScreenScrollbackLines))
	_, _ = screen.Write(historyGoldenOutput())
	screen.Resize(30, 8)
	_, _ = screen.Write(historyGoldenAfterResize())
	s := &managedSession{screen: screen}
	got, err := s.visibleScreen()
	if err != nil {
		t.Fatal(err)
	}
	t.Logf("golden screen: %q", got)
	if !bytes.HasPrefix(got, []byte("\x1b[8;8;30t")) || bytes.Contains(got, []byte("line 1\r")) || !bytes.Contains(got, []byte("last prompt")) {
		t.Fatalf("screen %q", got)
	}
	s.continuation.pending = make([]byte, protocol.MaxTerminalScreenCheckpointBytes)
	if _, err := s.visibleScreen(); !errors.Is(err, ErrResourceLimit) {
		t.Fatalf("a screen no reader takes: %v", err)
	}
}

func historyGoldenOutput() []byte {
	var out bytes.Buffer
	for i := 1; i <= 30; i++ {
		fmt.Fprintf(&out, "line %d\r\n", i)
	}
	out.WriteString("\x1b[?1049h\x1b[2J\x1b[Hfull screen program\x1b[?1049l")
	return out.Bytes()
}

func historyGoldenAfterResize() []byte {
	return []byte("wide 漢字 text that wraps over the thirty columns of this window\r\n\x1b[32mgreen\x1b[0m\r\n\x1b[?1049h\x1b[2J\x1b[H\x1b[7meditor\x1b[0m\r\n~\r\n~ last prompt")
}

func BenchmarkCapture(b *testing.B) {
	line := []byte("\x1b[32mok\x1b[0m  \tgithub.com/example/project/internal/thing\t0.412s\r\n")
	read := bytes.Repeat(line, history.PooledBufferSize/len(line))
	for _, archived := range []bool{false, true} {
		b.Run(fmt.Sprintf("archive=%v", archived), func(b *testing.B) {
			ring, _ := history.New(64 << 10)
			screen := newScreen(archiveSize, "linux")
			archive := &terminalArchive{budget: newArchiveBudget()}
			var modes terminalModeTracker
			var continuation screenContinuation
			b.SetBytes(int64(len(read)))
			for b.Loop() {
				before := modes.Modes()
				modes.Consume(read)
				event, err := ring.Append(1, read)
				if err != nil {
					b.Fatal(err)
				}
				if archived {
					archive.append(event.StartSequence, event.Data, archiveSize, before)
				}
				_, _ = screen.Write(event.Data)
				continuation.feed(event.Data)
			}
		})
	}
}
