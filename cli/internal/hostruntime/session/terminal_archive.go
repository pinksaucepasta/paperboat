package session

import (
	"bytes"
	"fmt"
	"sync"

	xterm "github.com/gitpod-io/xterm-go"
	"github.com/klauspost/compress/zstd"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
)

// Beside the short replay history each session keeps its raw output as compressed chunks, so a window can draw what
// came long before the screen it attached to: replaying the bytes through its own emulator costs the host no rows.
// The "history" terminal action hands them out, to the terminal's owner only. Memory only, nothing on disk.
const (
	// A chunk that does not compress at all still fits a structured frame once base64 encoded, which the app's
	// connection is bounded to. Clients refuse a chunk that unpacks to more than 1 MiB.
	archiveChunkBytes   = 32 << 10
	archiveSessionBytes = 4 << 20  // compressed, per session
	archiveTotalBytes   = 64 << 20 // compressed, all sessions of a manager
	archiveChunkCost    = 128      // what a chunk costs beyond its bytes, so tiny ones are bounded too

	// HistoryPageBytes bounds the compressed bytes of one answer; HistoryStructuredPageBytes is the bound on
	// connections whose answer must fit one structured frame (protocol.MaxStructuredFrame).
	HistoryPageBytes           = 256 << 10
	HistoryStructuredPageBytes = 40 << 10
)

// HistoryChunk is output [Start, End) as a zstd frame, both channels in order: a size change is the in-band
// ESC [ 8 ; rows ; columns t. Columns, Rows and Modes are what applied where it starts.
type HistoryChunk struct {
	Start   uint64 `json:"start"`
	End     uint64 `json:"end"`
	Columns uint16 `json:"columns"`
	Rows    uint16 `json:"rows"`
	Modes   string `json:"modes,omitempty"`
	Data    []byte `json:"data"`
}

// HistoryPage answers one "history" request. Chunks are oldest first and end where the page asked; NextBefore asks
// for the page before them and is 0 when there is nothing older. The first page (no before_sequence) also names the
// boundary it was taken at and Screen, a zstd frame of the visible screen there without any scrollback: a window that
// replayed the chunks paints it over its own visible rows, and no line is doubled or lost.
type HistoryPage struct {
	Boundary   uint64         `json:"boundary,omitempty"`
	Screen     []byte         `json:"screen,omitempty"`
	Chunks     []HistoryChunk `json:"chunks"`
	NextBefore uint64         `json:"next_before"`
}

// HistoryRequest names the attachment asking; a generation of 0 is an attachment that is not bound to one.
type HistoryRequest struct {
	AttachmentID string
	AccountID    string
	ClientID     string
	Generation   uint64
	Before       uint64
	MaxBytes     int
}

var archiveEncoder, _ = zstd.NewWriter(nil, zstd.WithEncoderLevel(zstd.SpeedFastest), zstd.WithEncoderCRC(false))

type archiveBudget struct {
	mu       sync.Mutex // the chunks of every archive
	total    int
	limit    int
	session  int
	archives map[*terminalArchive]struct{}
}

func newArchiveBudget() *archiveBudget {
	return &archiveBudget{limit: archiveTotalBytes, session: archiveSessionBytes, archives: map[*terminalArchive]struct{}{}}
}

type terminalArchive struct {
	budget *archiveBudget
	// The chunk being collected, guarded by the session's opMu.
	pending []byte
	scratch []byte
	start   uint64
	columns uint16
	rows    uint16
	modes   TerminalModes
	// Guarded by budget.mu.
	chunks []HistoryChunk
	bytes  int
}

// append takes output that begins at sequence start. It allocates only when a chunk is sealed.
func (a *terminalArchive) append(start uint64, data []byte, size pty.Dimensions, modes TerminalModes) {
	if a == nil { // tests build sessions without one
		return
	}
	if start != a.start+uint64(len(a.pending)) { // a gap (the first output, or after a clear): nothing older joins on
		a.clear()
		a.start = start
	}
	for len(data) > 0 {
		if a.pending == nil {
			a.pending = make([]byte, 0, archiveChunkBytes)
		}
		if len(a.pending) == 0 {
			a.columns, a.rows, a.modes = size.Columns, size.Rows, modes
		}
		n := min(len(data), archiveChunkBytes-len(a.pending))
		a.pending = append(a.pending, data[:n]...)
		data = data[n:]
		if len(a.pending) == archiveChunkBytes {
			a.seal()
		}
	}
}

// seal compresses what was collected into a chunk and drops the oldest chunks over the bounds.
func (a *terminalArchive) seal() {
	if len(a.pending) == 0 {
		return
	}
	a.scratch = archiveEncoder.EncodeAll(a.pending, a.scratch[:0])
	chunk := HistoryChunk{Start: a.start, End: a.start + uint64(len(a.pending)), Columns: a.columns, Rows: a.rows, Modes: a.modes.ResumeSequence(), Data: bytes.Clone(a.scratch)}
	a.start, a.pending = chunk.End, a.pending[:0]

	b := a.budget
	b.mu.Lock()
	defer b.mu.Unlock()
	a.chunks = append(a.chunks, chunk)
	a.bytes += len(chunk.Data) + archiveChunkCost
	b.total += len(chunk.Data) + archiveChunkCost
	b.archives[a] = struct{}{}
	for a.bytes > b.session {
		b.dropOldestLocked(a)
	}
	for b.total > b.limit {
		var most *terminalArchive
		for other := range b.archives {
			if most == nil || other.bytes > most.bytes {
				most = other
			}
		}
		b.dropOldestLocked(most)
	}
}

func (b *archiveBudget) dropOldestLocked(a *terminalArchive) {
	cost := len(a.chunks[0].Data) + archiveChunkCost
	a.chunks[0] = HistoryChunk{} // the slice's backing array must not keep its bytes
	a.chunks = a.chunks[1:]
	a.bytes -= cost
	b.total -= cost
	if len(a.chunks) == 0 {
		delete(b.archives, a)
	}
}

func (a *terminalArchive) clear() {
	if a == nil {
		return
	}
	a.pending = a.pending[:0]
	b := a.budget
	b.mu.Lock()
	defer b.mu.Unlock()
	b.total -= a.bytes
	a.chunks, a.bytes = nil, 0
	delete(b.archives, a)
}

// page returns the newest chunks ending at or before `before`, at most maxBytes of them compressed.
func (a *terminalArchive) page(before uint64, maxBytes int) ([]HistoryChunk, uint64) {
	a.budget.mu.Lock()
	defer a.budget.mu.Unlock()
	last := len(a.chunks)
	for last > 0 && a.chunks[last-1].End > before {
		last--
	}
	first, size := last, 0
	for first > 0 && size+len(a.chunks[first-1].Data) <= maxBytes {
		first--
		size += len(a.chunks[first].Data)
	}
	next := uint64(0)
	if first > 0 {
		next = before
		if first < last {
			next = a.chunks[first].Start
		}
	}
	return append([]HistoryChunk{}, a.chunks[first:last]...), next
}

// History answers a window of the terminal's owner; a shared role, another attachment or a gone generation is refused.
func (m *Manager) History(sessionID string, request HistoryRequest) (HistoryPage, error) {
	session, err := m.get(sessionID)
	if err != nil {
		return HistoryPage{}, err
	}
	session.opMu.Lock()
	defer session.opMu.Unlock()
	_, generation := session.lifecycle.Snapshot()
	if request.Generation != 0 && request.Generation != generation {
		return HistoryPage{}, &StaleGenerationError{CurrentGeneration: generation}
	}
	participant, ok := session.participants[request.AttachmentID]
	_, latest, _ := session.history.Bounds()
	if !ok || participant.Role != "owner" || participant.AccountID != request.AccountID || participant.ClientID != request.ClientID ||
		request.Before > latest || request.MaxBytes < HistoryStructuredPageBytes || request.MaxBytes > HistoryPageBytes {
		return HistoryPage{}, ErrInvalidInput
	}
	if state, _, err := session.fanout.Status(request.AttachmentID); err != nil || state != Attached {
		return HistoryPage{}, ErrInvalidInput
	}
	page := HistoryPage{}
	before, room := request.Before, request.MaxBytes
	if before == 0 {
		if session.screen == nil {
			return HistoryPage{}, ErrInvalidInput
		}
		screen, err := session.visibleScreen()
		if err != nil {
			return HistoryPage{}, err
		}
		page.Screen = archiveEncoder.EncodeAll(screen, nil)
		if len(page.Screen) > room {
			return HistoryPage{}, ErrResourceLimit
		}
		// What is between the last chunk and here becomes a chunk, so every page ends on a chunk boundary.
		session.archive.seal()
		page.Boundary, before, room = latest, latest, room-len(page.Screen)
	}
	page.Chunks, page.NextBefore = session.archive.page(before, room)
	return page, nil
}

// visibleScreen is the checkpoint without its scrollback. The caller holds opMu.
func (s *managedSession) visibleScreen() ([]byte, error) {
	if s.continuation.overflow {
		return nil, ErrResourceLimit
	}
	none := 0
	screen := fmt.Appendf(nil, "\x1b[8;%d;%dt", s.screen.Rows(), s.screen.Cols())
	screen = append(screen, xterm.NewSerializeAddon(s.screen).Serialize(&xterm.SerializeOptions{Scrollback: &none})...)
	return append(screen, s.continuation.pending...), nil
}
