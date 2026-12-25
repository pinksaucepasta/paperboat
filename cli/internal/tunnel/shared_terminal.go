package tunnel

import (
	"context"
	"encoding/json"
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

var ErrTerminalViewOnly = errors.New("this terminal is view-only; ask the session owner for interactive access")

// agentReads reports an AI agent attaching to a terminal that must exist already: it joins like a shared attachment, so
// looking at a terminal can never start a shell, and asks for the screen instead of a raw tail.
func agentReads(target *resolver.TerminalTarget) bool {
	return terminalprotocol.AgentAttachment(target.InputAttachmentID) && !target.RestartIfNotRunning
}

// Shared attachments never create or restart the owner's shell. A zero cursor
// asks the runtime for its atomic bounded recent tail, including pre-join output.
func (c *helperTerminalConn) initializeShared(ctx context.Context) error {
	if c.target.SessionID == "" {
		return errors.New("shared terminal descriptor is missing session ID")
	}
	from := uint64(max(0, c.target.AfterSequence))
	attach := func(cursor uint64) (helperFrame, error) {
		payload, _ := json.Marshal(map[string]any{"action": "attach", "session_id": c.target.SessionID, "name": c.target.SessionName, "attachment_id": c.target.InputAttachmentID, "from_sequence": cursor, "at_live_boundary": agentReads(c.target)})
		return c.requestSync(ctx, "terminal.v1", payload)
	}
	frame, err := attach(from)
	var remote *helperRemoteError
	if from > 0 && errors.As(err, &remote) && remote.Code == "replay_gap" && remote.Details != nil && remote.Details.EarliestSequence <= remote.Details.LatestSequence {
		if c.target.ReplayGapSink != nil {
			c.target.ReplayGapSink(remote.Details.RequestedSequence, remote.Details.EarliestSequence, remote.Details.LatestSequence)
		}
		// Do not advance the committed cursor past unread retained output.
		c.initial = append(c.initial, helperOutput{data: []byte(terminalprotocol.ReplayGapMarker)})
		from = 0
		frame, err = attach(0)
	}
	if err != nil {
		return err
	}
	return c.finishAttachment(frame, false, 0, from)
}
