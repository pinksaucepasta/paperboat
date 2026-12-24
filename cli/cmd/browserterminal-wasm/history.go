package main

import (
	"encoding/json"
	"errors"
	"strconv"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

// historyPageBytes keeps one answer small, so the keys typed while history loads are not behind a long frame.
const historyPageBytes = 128 << 10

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
	if answer.Result.Unpack() != nil {
		return protocol.TerminalHistoryPage{}, errHistory
	}
	return answer.Result, nil
}

func historySequence(value string) (uint64, bool) {
	before, err := strconv.ParseUint(value, 10, 64)
	return before, err == nil
}
