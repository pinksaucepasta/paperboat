//go:build js && wasm

package browserterminal

import (
	"encoding/json"
	"syscall/js"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
)

// machineRangeIdle ends a range whose connection has gone quiet; the page reconnects and asks for the rest.
const machineRangeIdle = 30 * time.Second

func machineCall(args []js.Value) (*browserTerminal, machinechannel.Request, json.RawMessage, any) {
	var request machinechannel.Request
	if len(args) != 2 || args[1].Type() != js.TypeObject {
		return nil, request, nil, errorObject("invalid_request", "The machine request is invalid.")
	}
	payload := json.RawMessage(js.Global().Get("JSON").Call("stringify", args[1]).String())
	if len(payload) > callRequestMax || json.Unmarshal(payload, &request) != nil {
		return nil, request, nil, errorObject("invalid_request", "The machine request is invalid.")
	}
	connection := getConnection(args[0].String())
	if connection == nil || connection.config.Mode != connectionModeMachine {
		return nil, request, nil, errorObject("connection_closed", "The connection to the machine is closed.")
	}
	return connection, request, payload, nil
}

// apiMachineRequest(connectionID, payload) sends one machine.v1 request that has no stream and resolves {result} or
// {error, message}.
func apiMachineRequest(_ js.Value, args []js.Value) any {
	connection, _, payload, failed := machineCall(args)
	if failed != nil {
		return failed
	}
	return browserPromise(func() any {
		return connection.call(machinechannel.Capability, payload, connection.machineReady, browserMachineFailure, nil)
	})
}

// apiMachineRead(connectionID, payload) reads one Inbox range and resolves {result: InboxRange, data: Uint8Array}.
func apiMachineRead(_ js.Value, args []js.Value) any {
	connection, request, payload, failed := machineCall(args)
	if failed != nil {
		return failed
	}
	return browserPromise(func() any {
		var answer struct {
			Result struct {
				machinechannel.InboxRange
				StreamID uint32 `json:"stream_id"`
			} `json:"result"`
		}
		var pending *machineRange
		_, failed := connection.callFrame(machinechannel.Capability, payload, connection.machineReady, browserMachineFailure, func(response protocol.Frame) {
			// In the read loop, before the range's first frame.
			if response.Type != "response" || json.Unmarshal(response.Payload, &answer) != nil {
				return
			}
			if pending = newMachineRange(answer.Result.InboxRange, answer.Result.StreamID, request.Offset, request.Length); pending != nil {
				connection.mu.Lock()
				connection.machineRanges[answer.Result.StreamID] = pending
				connection.mu.Unlock()
			}
		})
		if failed != nil {
			return failed
		}
		if pending == nil {
			return errorObject("invalid_response", "The machine returned an invalid answer.")
		}
		defer func() {
			connection.mu.Lock()
			delete(connection.machineRanges, answer.Result.StreamID)
			connection.mu.Unlock()
		}()
		if !connection.waitMachineRange(pending) {
			connection.closeTransport() // its frames may still arrive: nothing on this connection can tell them apart
			return errorObject("connection_closed", "The connection to the machine was lost.")
		}
		declared, _ := json.Marshal(answer.Result.InboxRange)
		return jsObject(map[string]any{"result": json.RawMessage(declared), "data": jsByteArray(pending.data)})
	})
}

func (connection *browserTerminal) waitMachineRange(pending *machineRange) bool {
	ticker := time.NewTicker(time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-pending.done:
			return true
		case <-connection.fileDone:
			return false
		case <-ticker.C:
			if time.Since(time.Unix(0, connection.heard.Load())) > machineRangeIdle {
				return false
			}
		}
	}
}

// takeMachineFrame hands a binary frame to the range it belongs to, in the read loop.
func (connection *browserTerminal) takeMachineFrame(frame protocol.TerminalOutputFrame) error {
	connection.mu.Lock()
	pending := connection.machineRanges[frame.StreamID]
	connection.mu.Unlock()
	if pending == nil || !pending.add(frame) {
		return &terminalConnectError{state: "transport-error", code: "invalid_output", message: "The machine sent data that was not asked for."}
	}
	return nil
}
