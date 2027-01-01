package tunnel

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/coder/websocket"
	"github.com/klauspost/compress/zstd"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/resolver"
	"github.com/pinksaucepasta/paperboat/shared/terminalprotocol"
)

// The host replays from byte 20 on, the terminal showed 5 bytes and joins again at 24, where the host's screen ends.
func TestMissedOutputComesFromTheHostsHistory(t *testing.T) {
	const output = "0123456789abcdefghijklmnopqrstuvwxyz"
	encoder, _ := zstd.NewWriter(nil)
	chunk := func(start, end uint64) protocol.TerminalHistoryChunk {
		return protocol.TerminalHistoryChunk{Start: start, End: end, Columns: 80, Rows: 24, Data: encoder.EncodeAll([]byte(output[start:end]), nil)}
	}
	for name, test := range map[string]struct {
		pages map[uint64]protocol.TerminalHistoryPage
		want  string
		live  int // frames the program prints before the history answer
	}{
		"kept": {map[uint64]protocol.TerminalHistoryPage{
			0:  {Boundary: 26, Chunks: []protocol.TerminalHistoryChunk{chunk(12, 20), chunk(20, 26)}, NextBefore: 12},
			12: {Chunks: []protocol.TerminalHistoryChunk{chunk(0, 12)}},
		}, output[5:30], 0},
		"kept while the program prints": {map[uint64]protocol.TerminalHistoryPage{
			0: {Boundary: 26, Chunks: []protocol.TerminalHistoryChunk{chunk(0, 26)}},
		}, output[5:36], 6},
		"gone": {map[uint64]protocol.TerminalHistoryPage{
			0: {Boundary: 26, Chunks: []protocol.TerminalHistoryChunk{chunk(12, 26)}},
		}, terminalprotocol.ReplayGapMarker + terminalModesOff + "\x1b[?1006hSCREEN" + output[24:30], 0},
	} {
		t.Run(name, func(t *testing.T) {
			server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				ws, err := websocket.Accept(w, r, &websocket.AcceptOptions{Subprotocols: []string{helperWebSocketSubprotocol}, CompressionMode: websocket.CompressionDisabled})
				if err != nil {
					t.Error(err)
					return
				}
				defer ws.Close(websocket.StatusNormalClosure, "")
				answer := func(frame helperFrame, kind, payload string) {
					writeHelperTestFrame(t, ws, helperFrame{Type: kind, RequestID: frame.RequestID, Version: helperProtocolVersion, Payload: json.RawMessage(payload)})
				}
				for {
					kind, data, err := ws.Read(context.Background())
					if err != nil {
						return
					}
					if kind != websocket.MessageText {
						continue // an acknowledgement
					}
					frame, err := decodeHelperFrame(data)
					if err != nil {
						t.Error(err)
						return
					}
					var request struct {
						Action string `json:"action"`
						From   uint64 `json:"from_sequence"`
						Before uint64 `json:"before_sequence"`
					}
					_ = json.Unmarshal(frame.Payload, &request)
					switch {
					case frame.Type == "hello":
						answer(frame, "welcome", `{"version":"1.0","capabilities":["health.v1","terminal.v1"]}`)
					case request.Action == "create":
						answer(frame, "response", `{"result":{"state":"running","generation":1,"earliest_sequence":20,"latest_sequence":24,"existing":true}}`)
					case request.Action == "attach" && request.From < 20:
						answer(frame, "error", `{"code":"replay_gap","details":{"requested_sequence":5,"earliest_sequence":20,"latest_sequence":22}}`)
					case request.Action == "attach":
						answer(frame, "response", `{"result":{"stream_id":10,"attachment_lease":1,"attachment_id":"att_1","session":{"snapshot":{"generation":1,"terminal_modes":{"mouse_sgr":true}}}}}`)
						screen, err := protocol.EncodeTerminalOutputGated(protocol.TerminalOutputFrame{Channel: protocol.TerminalScreenCheckpoint, StreamID: 10, StartSequence: 24, Data: []byte("\x01SCREEN")}, nil, nil)
						if err != nil {
							t.Error(err)
						}
						_ = ws.Write(context.Background(), websocket.MessageBinary, screen)
						writeHelperTestBinary(t, ws, 10, 24, []byte(output[24:30]))
					case request.Action == "history":
						for i := range test.live {
							writeHelperTestBinary(t, ws, 10, uint64(30+i), []byte(output[30+i:31+i]))
						}
						page, _ := json.Marshal(map[string]any{"result": test.pages[request.Before]})
						answer(frame, "response", string(page))
					}
				}
			}))
			defer server.Close()
			u, _ := url.Parse(server.URL)
			u.Scheme, u.Path = strings.Replace(u.Scheme, "http", "ws", 1), "/v1/runtime"
			cursor := 0
			target := &resolver.TerminalTarget{Protocol: "paperboat.terminal.v1", Auth: resolver.AuthTarget{Method: "bearer", Token: "helper-token"}, SessionID: "ses_gap", AfterSequence: 5, SequenceSink: func(value int) { cursor = value }}
			link, _, err := websocket.Dial(context.Background(), u.String(), &websocket.DialOptions{Subprotocols: []string{helperWebSocketSubprotocol}, CompressionMode: websocket.CompressionDisabled})
			if err != nil {
				t.Fatal(err)
			}
			message := &helperWebSocketConnection{ws: link}
			if _, err := helperHandshake(context.Background(), message); err != nil {
				t.Fatal(err)
			}
			conn, err := newInitializedHelperTerminalConn(context.Background(), message, target, 1)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close()
			got := make([]byte, len(test.want))
			if _, err := io.ReadFull(conn, got); err != nil || string(got) != test.want {
				t.Fatalf("read %q (%v), want %q", got, err, test.want)
			}
			if cursor != 30+test.live {
				t.Fatalf("the cursor is at %d", cursor)
			}
		})
	}
}
