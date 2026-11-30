package tunnel

import (
	"context"
	"encoding/json"
	"io"
	"testing"
)

type scriptedHelperMessages struct {
	messages []scriptedHelperMessage
}
type scriptedHelperMessage struct {
	kind helperMessageType
	data []byte
}

func (s *scriptedHelperMessages) ReadMessage(context.Context) (helperMessageType, []byte, error) {
	if len(s.messages) == 0 {
		return 0, nil, io.EOF
	}
	next := s.messages[0]
	s.messages = s.messages[1:]
	return next.kind, next.data, nil
}
func (*scriptedHelperMessages) WriteMessage(context.Context, helperMessageType, []byte) error {
	return nil
}
func (*scriptedHelperMessages) Close() error { return nil }

func heartbeatMessage(t *testing.T) scriptedHelperMessage {
	t.Helper()
	data, err := json.Marshal(helperFrame{Type: "heartbeat", RequestID: "heartbeat", Version: helperProtocolVersion})
	if err != nil {
		t.Fatal(err)
	}
	return scriptedHelperMessage{helperStructuredMessage, data}
}
