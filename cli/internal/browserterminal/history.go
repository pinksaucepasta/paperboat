package browserterminal

import (
	"encoding/json"
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

var errHistory = errors.New("invalid terminal history")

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
