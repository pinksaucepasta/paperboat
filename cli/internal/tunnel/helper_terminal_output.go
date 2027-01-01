package tunnel

import (
	"encoding/json"
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

func (c *helperTerminalConn) decodeHelperBinary(data []byte) (helperOutput, error) {
	started := time.Now()
	frame, err := protocol.DecodeTerminalOutput(data)
	c.compressionDecodeNanos.Add(uint64(time.Since(started).Nanoseconds()))
	if err != nil || frame.StreamID != c.streamID {
		c.compressionDecodeFailures.Add(1)
		return helperOutput{}, errors.New("helper binary frame is invalid")
	}
	if diagnostics.TerminalHopsEnabled() && c.target != nil {
		diagnostics.TerminalHop("client_decode", c.target.SessionID, frame.StartSequence, frame.StartSequence+uint64(len(frame.Data)), time.Now())
	}
	c.compressionDecodedBytes.Add(uint64(len(frame.Data)))
	c.compressionEncodedBytes.Add(uint64(len(data) - protocol.TerminalOutputHeaderBytes))
	if frame.Encoding == protocol.TerminalOutputZstd {
		c.compressionZstdFrames.Add(1)
	} else {
		c.compressionRawFrames.Add(1)
	}
	if frame.Channel == protocol.TerminalScreenCheckpoint {
		return c.decodeScreenCheckpoint(frame)
	}
	if c.checkpointActive || frame.Channel != protocol.TerminalStdout && frame.Channel != protocol.TerminalStderr {
		return helperOutput{}, errors.New("helper terminal output interrupted its screen checkpoint")
	}
	return helperOutput{byteCursor: true, data: frame.Data, endSequence: frame.StartSequence + uint64(len(frame.Data))}, nil
}

func (c *helperTerminalConn) TerminalCompressionTelemetry() TerminalCompressionTelemetry {
	return TerminalCompressionTelemetry{
		RawFrames: c.compressionRawFrames.Load(), ZstdFrames: c.compressionZstdFrames.Load(),
		DecodedBytes: c.compressionDecodedBytes.Load(), EncodedBytes: c.compressionEncodedBytes.Load(),
		DecodeNanos: c.compressionDecodeNanos.Load(), DecodeFailures: c.compressionDecodeFailures.Load(),
	}
}

func (c *helperTerminalConn) decodeScreenCheckpoint(frame protocol.TerminalOutputFrame) (helperOutput, error) {
	if len(frame.Data) == 0 || frame.Data[0] > 1 {
		return helperOutput{}, errors.New("invalid terminal screen checkpoint")
	}
	first := !c.checkpointActive
	if first {
		c.checkpointActive = true
		c.checkpointSequence = frame.StartSequence
		c.checkpointBytes = 0
	}
	if frame.StartSequence != c.checkpointSequence || len(frame.Data)-1 > protocol.MaxTerminalScreenCheckpointBytes-c.checkpointBytes {
		return helperOutput{}, errors.New("terminal screen checkpoint exceeds its boundary or size")
	}
	c.checkpointBytes += len(frame.Data) - 1
	output := helperOutput{checkpoint: true, data: frame.Data[1:]}
	if first && c.target != nil && terminalprotocol.AgentAttachment(c.target.InputAttachmentID) {
		// An agent draws the terminal itself: a screen that replaces output it missed starts from an empty one.
		output.data = append([]byte("\x1bc"), output.data...)
	}
	if frame.Data[0] == 1 {
		c.checkpointActive = false
		output.endSequence = frame.StartSequence
	}
	return output, nil
}

// terminalModesOff ends every mode helperResponseTerminalModes can assert.
const terminalModesOff = "\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1015l\x1b[?1006l\x1b[?2004l\x1b[?1004l"

// helperResponseTerminalModes lists the modes to re-assert for a joiner. The alternate screen is not one of them: the
// screen checkpoint (main rows, ESC[?1049h, alternate rows) enters it itself, and entering it first would write the
// main rows into the alternate buffer, where they are lost when the application leaves it.
func helperResponseTerminalModes(frame helperFrame) string {
	var response struct {
		Result struct {
			Session struct {
				Snapshot struct {
					TerminalModes struct {
						AlternateScreen bool `json:"alternate_screen"`
						MouseClick      bool `json:"mouse_click"`
						MouseDrag       bool `json:"mouse_drag"`
						MouseMotion     bool `json:"mouse_motion"`
						MouseURXVT      bool `json:"mouse_urxvt"`
						MouseSGR        bool `json:"mouse_sgr"`
						FocusEvents     bool `json:"focus_events"`
						BracketedPaste  bool `json:"bracketed_paste"`
					} `json:"terminal_modes"`
				} `json:"snapshot"`
			} `json:"session"`
		} `json:"result"`
	}
	if json.Unmarshal(frame.Payload, &response) != nil {
		return ""
	}
	m := response.Result.Session.Snapshot.TerminalModes
	var out strings.Builder
	for _, item := range []struct {
		on bool
		id string
	}{{m.MouseClick, "1000"}, {m.MouseDrag, "1002"}, {m.MouseMotion, "1003"}, {m.MouseURXVT, "1015"}, {m.MouseSGR, "1006"}, {m.BracketedPaste, "2004"}, {m.FocusEvents, "1004"}} {
		if item.on {
			out.WriteString("\x1b[?")
			out.WriteString(item.id)
			out.WriteByte('h')
		}
	}
	return out.String()
}
