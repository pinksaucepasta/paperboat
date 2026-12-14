package tunnel

import (
	"context"
	"encoding/json"
	"errors"
)

// helperHandshake is the test-only client handshake copied from the deleted
// production helper of the same name (helper_websocket.go): it speaks the
// hello/welcome negotiation tests use against a real helper server.
func helperHandshake(ctx context.Context, message helperMessageConnection) (bool, error) {
	payload, _ := json.Marshal(map[string]any{"min_version": helperProtocolVersion, "max_version": helperProtocolVersion, "capabilities": helperCapabilities()})
	requestID := helperID("request")
	if err := writeHelperFrame(ctx, message, helperFrame{Type: "hello", RequestID: requestID, Version: helperProtocolVersion, Payload: payload}); err != nil {
		return false, err
	}
	frame, err := readHelperStructured(ctx, message)
	if err != nil {
		return false, err
	}
	if frame.Type == "error" {
		return false, decodeHelperError(frame)
	}
	if frame.Type != "welcome" || frame.RequestID != requestID {
		return false, errors.New("helper returned an invalid protocol welcome")
	}
	var welcome struct {
		Version      string   `json:"version"`
		Capabilities []string `json:"capabilities"`
	}
	if json.Unmarshal(frame.Payload, &welcome) != nil || welcome.Version != helperProtocolVersion || !containsString(welcome.Capabilities, "terminal.v1") || !containsString(welcome.Capabilities, "health.v1") {
		return false, errors.New("helper did not negotiate required capabilities")
	}
	return true, nil
}
