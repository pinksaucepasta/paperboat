package server

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/coder/websocket"
	pberrors "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

// An answer over the frame limit used to be dropped without a word: its caller waited until its own timeout.
func TestOversizedAnswerBecomesAnErrorForItsRequest(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 20*time.Second)
	defer cancel()
	large, _ := json.Marshal(strings.Repeat("x", protocol.MaxStructuredFrame))
	results := make(chan [2]error, 1)
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		connection, err := websocket.Accept(w, r, nil)
		if err != nil {
			results <- [2]error{err, err}
			return
		}
		serverCtx, stop := context.WithCancel(ctx)
		defer stop()
		writer := newLockedWriter(&webSocketConnection{connection: connection, ctx: serverCtx, cancel: stop})
		defer writer.close()
		results <- [2]error{
			writer.write(protocol.Frame{Type: "response", RequestID: "large", Version: protocol.ProtocolVersion, Payload: large}),
			writer.write(protocol.Frame{Type: "response", RequestID: "next", Version: protocol.ProtocolVersion, Payload: json.RawMessage(`{}`)}),
		}
	}))
	defer server.Close()
	client, _, err := websocket.Dial(ctx, "ws"+server.URL[len("http"):], nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.CloseNow()
	read := func() (frame protocol.Frame) {
		t.Helper()
		_, message, err := client.Read(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(message, &frame); err != nil {
			t.Fatal(err)
		}
		return frame
	}
	refused := read()
	var reason pberrors.Error
	if err := json.Unmarshal(refused.Payload, &reason); err != nil {
		t.Fatal(err)
	}
	if refused.Type != "error" || refused.RequestID != "large" || string(reason.Code) != string(protocol.Oversized) || reason.Retryable {
		t.Fatalf("oversized answer arrived as %s for %q: %+v", refused.Type, refused.RequestID, reason)
	}
	if next := read(); next.Type != "response" || next.RequestID != "next" {
		t.Fatalf("the connection did not carry the next answer: %s for %q", next.Type, next.RequestID)
	}
	written := <-results
	var oversized *protocol.Error
	if !errors.As(written[0], &oversized) || oversized.Code != protocol.Oversized || written[1] != nil {
		t.Fatalf("writes reported %v and %v", written[0], written[1])
	}
}
