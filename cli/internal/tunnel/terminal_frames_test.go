package tunnel

import (
	"runtime"
	"strconv"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

// The host serves a terminal on after every frame a client can send; one it did not list ended the connection.
// A new opcode fails here until it has its frame.
func TestHostKeepsTheTerminalAfterEveryClientFrame(t *testing.T) {
	kept, filler := "printf 'PB_%s\\n' KEPT\n", ":\n"
	if runtime.GOOS == "windows" {
		kept, filler = "echo PB_^KEPT\r", "rem\r"
	}
	frames := map[byte]func(link *helperTerminalConn) ([]byte, error){
		protocol.TerminalInputOpcode: func(link *helperTerminalConn) ([]byte, error) {
			return protocol.EncodeTerminalInput(protocol.TerminalInputFrame{StreamID: link.streamID, Sequence: 1, Data: []byte(kept)}, nil)
		},
		protocol.TerminalInputZstdOpcode: func(link *helperTerminalConn) ([]byte, error) {
			lines := strings.Repeat(filler, 600) + kept // long enough to be compressed
			return protocol.EncodeTerminalInputAdaptive(protocol.TerminalInputFrame{StreamID: link.streamID, Sequence: 1, Data: []byte(lines)}, nil)
		},
		protocol.TerminalACKOpcode: func(link *helperTerminalConn) ([]byte, error) {
			return protocol.EncodeTerminalACK(protocol.TerminalACKFrame{StreamID: link.streamID}, nil)
		},
		protocol.TerminalResizeOpcode: func(link *helperTerminalConn) ([]byte, error) {
			return protocol.EncodeTerminalResize(protocol.TerminalResizeFrame{StreamID: link.streamID, Columns: 100, Rows: 30, Sequence: 1}, nil)
		},
		protocol.TerminalActivityOpcode: func(link *helperTerminalConn) ([]byte, error) {
			return protocol.EncodeTerminalActivity(protocol.TerminalActivityFrame{StreamID: link.streamID}, nil)
		},
		protocol.TerminalVisibleOpcode: func(link *helperTerminalConn) ([]byte, error) {
			return protocol.EncodeTerminalVisible(protocol.TerminalVisibleFrame{StreamID: link.streamID, Visible: true}, nil)
		},
		protocol.TerminalOutputOpcode: nil, // only the host sends it
		protocol.TerminalEOFOpcode:    nil, // ends the input of an exec or SSH stream; a terminal has no such end
	}
	for opcode := protocol.TerminalInputOpcode; opcode < protocol.TerminalOpcodeEnd; opcode++ {
		encode, listed := frames[opcode]
		if !listed {
			t.Errorf("opcode %d has no frame in this test", opcode)
		}
		if encode == nil {
			continue
		}
		t.Run(strconv.Itoa(int(opcode)), func(t *testing.T) {
			host, authorizer, _, target := terminalReplayHost(t)
			link := attachReplayTerminal(t, host, authorizer, &target, newExecCanaryWire())
			frame, err := encode(link)
			if err != nil || frame[0] != opcode {
				t.Fatalf("frame of opcode %d: %v", opcode, err)
			}
			if err := link.message.WriteMessage(t.Context(), helperBinaryMessage, frame); err != nil {
				t.Fatal(err)
			}
			if opcode != protocol.TerminalInputOpcode && opcode != protocol.TerminalInputZstdOpcode {
				if _, err := link.Write([]byte(kept)); err != nil {
					t.Fatal(err)
				}
			}
			terminalReadUntil(t, link, []byte("PB_KEPT"))
		})
	}
}
