package protocol

import (
	"errors"

	"github.com/klauspost/compress/zstd"
)

// TerminalHistoryChunkMax bounds one unpacked chunk, so a machine cannot make a window take more.
const TerminalHistoryChunkMax = 1 << 20

// TerminalHistoryPageMax bounds the output one page unpacks to, all its chunks together: the machine puts no more in
// a page and a reader refuses more, since a few bytes of zstd can stand for a megabyte.
const TerminalHistoryPageMax = 4 << 20

var (
	historyChunkDecoder, _  = zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(TerminalHistoryChunkMax))
	historyScreenDecoder, _ = zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(MaxTerminalScreenCheckpointBytes))
	errTerminalHistory      = errors.New("invalid terminal history")
)

// Unpack replaces the zstd frames with their bytes: every chunk whole, in order and of the length it names. The lengths
// are added up before anything is unpacked.
func (p *TerminalHistoryPage) Unpack() error {
	total := uint64(0)
	for i, chunk := range p.Chunks {
		if chunk.End <= chunk.Start || chunk.End-chunk.Start > TerminalHistoryChunkMax || chunk.Columns == 0 || chunk.Rows == 0 ||
			chunk.Columns > 1000 || chunk.Rows > 1000 || len(chunk.Modes) > 256 || i > 0 && chunk.Start != p.Chunks[i-1].End {
			return errTerminalHistory
		}
		if total += chunk.End - chunk.Start; total > TerminalHistoryPageMax {
			return errTerminalHistory
		}
	}
	if len(p.Screen) > 0 {
		screen, err := historyScreenDecoder.DecodeAll(p.Screen, nil)
		if err != nil {
			return errTerminalHistory
		}
		p.Screen = screen
	}
	for i, chunk := range p.Chunks {
		data, err := historyChunkDecoder.DecodeAll(chunk.Data, nil)
		if err != nil || uint64(len(data)) != chunk.End-chunk.Start {
			return errTerminalHistory
		}
		p.Chunks[i].Data = data
	}
	return nil
}

// TerminalHistoryChunk is output [Start, End) as a zstd frame, both channels in order: a size change is the in-band
// ESC [ 8 ; rows ; columns t. Columns, Rows and Modes are what applied where it starts.
type TerminalHistoryChunk struct {
	Start   uint64 `json:"start"`
	End     uint64 `json:"end"`
	Columns uint16 `json:"columns"`
	Rows    uint16 `json:"rows"`
	Modes   string `json:"modes,omitempty"`
	Data    []byte `json:"data"`
}

// TerminalHistoryPage answers one terminal.v1 "history" request ({before_sequence, max_bytes}, the owner only). Chunks are oldest first and end where the page asked; NextBefore asks
// for the page before them and is 0 when there is nothing older. The first page (no before_sequence) also names the
// boundary it was taken at and Screen, a zstd frame of the visible screen there without any scrollback: a window that
// replayed the chunks paints it over its own visible rows, and no line is doubled or lost.
type TerminalHistoryPage struct {
	Boundary   uint64                 `json:"boundary,omitempty"`
	Screen     []byte                 `json:"screen,omitempty"`
	Chunks     []TerminalHistoryChunk `json:"chunks"`
	NextBefore uint64                 `json:"next_before"`
}
