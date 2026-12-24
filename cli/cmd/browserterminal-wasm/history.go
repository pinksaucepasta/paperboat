package main

import (
	"encoding/json"
	"errors"
	"strconv"

	"github.com/klauspost/compress/zstd"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

// The page asks the machine for the output from before it attached and unpacks it here: a chunk holds at most
// historyChunkMax bytes and a screen at most a screen checkpoint, so a machine cannot make the page take more.
const (
	historyChunkMax = 1 << 20
	// historyPageBytes keeps one answer small, so the keys typed while history loads are not behind a long frame.
	historyPageBytes = 128 << 10
)

var (
	historyChunkDecoder, _  = zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(historyChunkMax))
	historyScreenDecoder, _ = zstd.NewReader(nil, zstd.WithDecoderConcurrency(1), zstd.WithDecoderMaxMemory(protocol.MaxTerminalScreenCheckpointBytes))
)

var errHistory = errors.New("invalid terminal history")

func historyRequest(sessionID string, before uint64) json.RawMessage {
	payload, _ := json.Marshal(map[string]any{"action": "history", "session_id": sessionID, "before_sequence": before, "max_bytes": historyPageBytes})
	return payload
}

// unpackHistory reads the machine's answer: every chunk whole, in order and of the length it names.
func unpackHistory(payload []byte) (protocol.TerminalHistoryPage, error) {
	var answer struct {
		Result protocol.TerminalHistoryPage `json:"result"`
	}
	if json.Unmarshal(payload, &answer) != nil {
		return protocol.TerminalHistoryPage{}, errHistory
	}
	page := answer.Result
	if len(page.Screen) > 0 {
		screen, err := historyScreenDecoder.DecodeAll(page.Screen, nil)
		if err != nil {
			return protocol.TerminalHistoryPage{}, errHistory
		}
		page.Screen = screen
	}
	for i, chunk := range page.Chunks {
		data, err := historyChunkDecoder.DecodeAll(chunk.Data, nil)
		if err != nil || chunk.End < chunk.Start || uint64(len(data)) != chunk.End-chunk.Start || chunk.Columns == 0 || chunk.Rows == 0 ||
			chunk.Columns > 1000 || chunk.Rows > 1000 || len(chunk.Modes) > 256 || i > 0 && chunk.Start != page.Chunks[i-1].End {
			return protocol.TerminalHistoryPage{}, errHistory
		}
		page.Chunks[i].Data = data
	}
	return page, nil
}

func historySequence(value string) (uint64, bool) {
	before, err := strconv.ParseUint(value, 10, 64)
	return before, err == nil
}
