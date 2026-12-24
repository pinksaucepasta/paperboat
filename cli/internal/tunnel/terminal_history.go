package tunnel

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/shared/supportref"
)

// History asks the machine, as this attachment's owner, for the output before `before` (0: the newest page, with the
// boundary and the visible screen there). The page comes back unpacked.
func (c *helperTerminalConn) History(ctx context.Context, before uint64) (protocol.TerminalHistoryPage, error) {
	none := protocol.TerminalHistoryPage{}
	id := helperID("request")
	response := make(chan helperFrame, 1)
	c.pendingMu.Lock()
	c.responses[id] = response
	c.pendingMu.Unlock()
	defer func() {
		c.pendingMu.Lock()
		delete(c.responses, id)
		c.pendingMu.Unlock()
	}()
	payload, err := json.Marshal(map[string]any{"action": "history", "session_id": c.target.SessionID, "attachment_id": c.attachmentID, "before_sequence": before})
	if err != nil {
		return none, err
	}
	ctx, cancel := context.WithTimeout(ctx, helperRequestTimeout)
	defer cancel()
	if err := c.writeFrame(helperFrame{Type: "request", RequestID: id, Version: helperProtocolVersion, OperationID: helperID("operation"), Capability: "terminal.v1", DeadlineMS: uint32(helperRequestTimeout / time.Millisecond), Payload: payload, SupportReference: supportref.FromContext(ctx)}); err != nil {
		return none, err
	}
	select {
	case frame := <-response:
		if frame.Type == "error" {
			return none, decodeHelperError(frame)
		}
		var answer struct {
			Result protocol.TerminalHistoryPage `json:"result"`
		}
		if frame.Type != "response" || json.Unmarshal(frame.Payload, &answer) != nil || answer.Result.Unpack() != nil {
			return none, errors.New("the machine returned invalid terminal history")
		}
		return answer.Result, nil
	case <-c.done:
		return none, ErrTransportLost
	case <-ctx.Done():
		return none, ctx.Err()
	}
}

// History asks over the current link.
func (c *ReconnectingConn) History(ctx context.Context, before uint64) (protocol.TerminalHistoryPage, error) {
	conn, err := c.waitCurrent(ctx)
	if err != nil {
		return protocol.TerminalHistoryPage{}, err
	}
	pager, ok := conn.(interface {
		History(context.Context, uint64) (protocol.TerminalHistoryPage, error)
	})
	if !ok {
		return protocol.TerminalHistoryPage{}, errors.New("this terminal link keeps no history")
	}
	return pager.History(ctx, before)
}
