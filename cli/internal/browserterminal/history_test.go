package browserterminal

import (
	"encoding/json"
	"testing"

	"github.com/klauspost/compress/zstd"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

func TestHistoryAnswersAreUnpackedWithinBounds(t *testing.T) {
	encoder, err := zstd.NewWriter(nil)
	if err != nil {
		t.Fatal(err)
	}
	pack := func(chunks ...protocol.TerminalHistoryChunk) []byte {
		payload, _ := json.Marshal(map[string]any{"result": protocol.TerminalHistoryPage{Boundary: 9, Screen: encoder.EncodeAll([]byte("screen"), nil), Chunks: chunks}})
		return payload
	}
	chunk := func(start uint64, data []byte) protocol.TerminalHistoryChunk {
		return protocol.TerminalHistoryChunk{Start: start, End: start + uint64(len(data)), Columns: 80, Rows: 24, Data: encoder.EncodeAll(data, nil)}
	}
	page, err := unpackHistory(pack(chunk(0, []byte("one")), chunk(3, []byte("two"))))
	if err != nil || string(page.Screen) != "screen" || string(page.Chunks[1].Data) != "two" || page.Boundary != 9 {
		t.Fatalf("page %+v: %v", page, err)
	}
	tooLarge := chunk(0, make([]byte, protocol.TerminalHistoryChunkMax+1))
	lies := chunk(0, []byte("one"))
	lies.End = 2
	narrow := chunk(0, []byte("one"))
	narrow.Columns = 0
	for name, payload := range map[string][]byte{
		"a chunk over 1 MiB": pack(tooLarge),
		"a wrong length":     pack(lies),
		"no size":            pack(narrow),
		"a gap":              pack(chunk(0, []byte("one")), chunk(4, []byte("two"))),
		"not zstd":           pack(protocol.TerminalHistoryChunk{End: 3, Columns: 80, Rows: 24, Data: []byte("one")}),
		"not JSON":           []byte("{"),
	} {
		if _, err := unpackHistory(payload); err == nil {
			t.Errorf("%s was accepted", name)
		}
	}
}
