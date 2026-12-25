package protocol

import (
	"testing"

	"github.com/klauspost/compress/zstd"
)

func TestTerminalHistoryPageIsBoundedAsAWhole(t *testing.T) {
	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	full := encoder.EncodeAll(make([]byte, TerminalHistoryChunkMax), nil)
	page := func(chunks int) *TerminalHistoryPage {
		p := &TerminalHistoryPage{}
		for i := range uint64(chunks) {
			p.Chunks = append(p.Chunks, TerminalHistoryChunk{Start: i * TerminalHistoryChunkMax, End: (i + 1) * TerminalHistoryChunkMax, Columns: 80, Rows: 24, Data: full})
		}
		return p
	}
	most := TerminalHistoryPageMax / TerminalHistoryChunkMax
	if p := page(most); p.Unpack() != nil || len(p.Chunks[most-1].Data) != TerminalHistoryChunkMax {
		t.Fatal("a page at the bound was refused")
	}
	over := page(most + 1)
	if over.Unpack() == nil || len(over.Chunks[0].Data) != len(full) {
		t.Fatal("a page over the bound was unpacked")
	}
	empty := &TerminalHistoryPage{Chunks: []TerminalHistoryChunk{{Start: 5, End: 5, Columns: 80, Rows: 24, Data: encoder.EncodeAll(nil, nil)}}}
	if empty.Unpack() == nil {
		t.Fatal("a chunk of nothing was accepted")
	}
}
