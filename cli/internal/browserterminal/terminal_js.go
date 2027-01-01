//go:build js && wasm

package browserterminal

import (
	"encoding/json"
	"errors"
	"net"
	"strconv"
	"syscall/js"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

func parseTerminalConfig(value js.Value) (terminalConfig, error) {
	config := terminalConfig{
		Mode:              stringProperty(value, "mode"),
		URL:               stringProperty(value, "url"),
		OwnerAccountID:    stringProperty(value, "owner_account_id"),
		MachineID:         stringProperty(value, "machine_id"),
		RootKeyID:         stringProperty(value, "root_key_id"),
		RootPublicKey:     stringProperty(value, "root_public_key"),
		RootFingerprint:   stringProperty(value, "root_fingerprint"),
		TerminalSessionID: stringProperty(value, "terminal_session_id"),
		TerminalName:      stringProperty(value, "terminal_name"),
		Role:              stringProperty(value, "role"),
		FromSequence:      0,
		AtLiveBoundary:    value.Get("at_live_boundary").Type() == js.TypeBoolean && value.Get("at_live_boundary").Bool(),
	}
	sequenceText := stringProperty(value, "from_sequence")
	if sequenceText != "" {
		parsed, err := strconv.ParseUint(sequenceText, 10, 64)
		if err != nil {
			return terminalConfig{}, err
		}
		config.FromSequence = parsed
	}
	protocolValues := value.Get("subprotocols")
	if protocolValues.Type() != js.TypeObject || protocolValues.Get("length").Int() < 1 || protocolValues.Get("length").Int() > 2 {
		return terminalConfig{}, errors.New("invalid terminal subprotocols")
	}
	for index := 0; index < protocolValues.Get("length").Int(); index++ {
		config.Subprotocols = append(config.Subprotocols, protocolValues.Index(index).String())
	}
	return config.validated()
}

// sendVisible says whether the window is on screen; only its owner's is asked for.
func (connection *browserTerminal) sendVisible(visible bool) error {
	connection.mu.Lock()
	defer connection.mu.Unlock()
	if connection.config.Role != "owner" {
		return nil
	}
	if !connection.attached || connection.tls == nil || connection.stopping.Load() {
		return net.ErrClosed
	}
	encoded, err := protocol.EncodeTerminalVisible(protocol.TerminalVisibleFrame{StreamID: connection.streamID, Visible: visible}, nil)
	if err != nil {
		return err
	}
	return connection.writes.enqueue(terminalWrite{kind: appKindBinary, payloads: [][]byte{encoded}, bytes: len(encoded) + 5})
}

// sendProbe checks the connection when the page becomes visible, focused or online: the host
// answers a heartbeat whose request id starts with probe_ at once, ahead of queued output, and the
// reply arrives as a "probe" event. The caller's deadline starts when it sends, so time spent hidden
// never counts.
func (connection *browserTerminal) sendProbe() (string, error) {
	requestID, err := randomID("probe")
	if err != nil {
		return "", err
	}
	encoded, err := json.Marshal(protocol.Frame{Type: "heartbeat", RequestID: requestID, Version: protocol.ProtocolVersion})
	if err != nil {
		return "", err
	}
	connection.mu.Lock()
	defer connection.mu.Unlock()
	if !connection.attached || connection.tls == nil || connection.stopping.Load() {
		return "", net.ErrClosed
	}
	if err := connection.writes.enqueue(terminalWrite{kind: appKindStructured, payloads: [][]byte{encoded}, bytes: len(encoded) + 5}); err != nil {
		return "", err
	}
	return requestID, nil
}

func (connection *browserTerminal) sendCursor() (string, error) {
	requestID, err := randomID("request")
	if err != nil {
		return "", err
	}
	operationID, err := randomID("operation")
	if err != nil {
		return "", err
	}
	payload, err := json.Marshal(map[string]string{"action": "cursor", "session_id": connection.config.TerminalSessionID})
	if err != nil {
		return "", err
	}
	connection.mu.Lock()
	defer connection.mu.Unlock()
	if !connection.attached || connection.tls == nil || connection.stopping.Load() || connection.cursorRequestID != "" {
		return "", net.ErrClosed
	}
	connection.cursorRequestID = requestID
	frame := protocol.Frame{Type: "request", RequestID: requestID, Version: protocol.ProtocolVersion, OperationID: operationID, Capability: "terminal.v1", DeadlineMS: 10000, Payload: payload}
	encoded, err := json.Marshal(frame)
	if err == nil {
		err = frame.Validate()
	}
	if err == nil {
		err = connection.writes.enqueue(terminalWrite{kind: appKindStructured, payloads: [][]byte{encoded}, bytes: len(encoded) + 5})
	}
	if err != nil {
		connection.cursorRequestID = ""
		return "", err
	}
	return requestID, nil
}

// markLagged makes the shared-output reader resync as if the edge had dropped records; false once the feed is gone.
func (connection *browserTerminal) markLagged() bool {
	connection.mu.Lock()
	ws := connection.websocket
	connection.mu.Unlock()
	if ws == nil {
		return false
	}
	ws.broadcasts.markLagged()
	return true
}

func (connection *browserTerminal) invoke(eventType string, values map[string]any) {
	if connection.callback.Type() != js.TypeFunction {
		return
	}
	values["type"] = eventType
	values["connection_id"] = connection.id
	defer func() {
		if recovered := recover(); recovered != nil && connection.emitFailed.CompareAndSwap(false, true) {
			reportPageError(recovered)
		}
	}()
	connection.callback.Invoke(jsObject(values))
}

// reportPageError hands a failure the page's own code caused (a throwing event callback) to the page's error handler,
// which its error tracker reports; this module has no tracker and must not stop the connection for it.
func reportPageError(recovered any) {
	report := js.Global().Get("reportError")
	if report.Type() != js.TypeFunction {
		return
	}
	defer func() { _ = recover() }() // a page whose error handler throws is past helping
	if thrown, ok := recovered.(js.Error); ok {
		report.Invoke(thrown.Value)
		return
	}
	report.Invoke(js.Global().Get("Error").New("browser terminal event could not be delivered"))
}
