//go:build js && wasm

package main

import (
	"strconv"
	"syscall/js"
)

// apiHistory(connectionID, before) resolves {result: page} or {error, message}; see lib/terminal/history.ts.
func apiHistory(_ js.Value, args []js.Value) any {
	if len(args) != 2 || args[1].Type() != js.TypeString {
		return errorObject("invalid_request", "The history request is invalid.")
	}
	before, ok := historySequence(args[1].String())
	connection := getConnection(args[0].String())
	if !ok || connection == nil || connection.config.Mode != connectionModeTerminal {
		return errorObject("connection_closed", "The terminal connection is closed. Reconnect to continue.")
	}
	payload := historyRequest(connection.config.TerminalSessionID, before)
	return browserPromise(func() any {
		response, failed := connection.callFrame("terminal.v1", payload, true, browserHistoryFailure, nil)
		if failed != nil {
			return failed
		}
		page, err := unpackHistory(response.Payload)
		if err != nil {
			return errorObject("invalid_response", "The machine returned an invalid response.")
		}
		chunks := make([]any, len(page.Chunks))
		for i, chunk := range page.Chunks {
			chunks[i] = jsObject(map[string]any{
				"start": strconv.FormatUint(chunk.Start, 10), "end": strconv.FormatUint(chunk.End, 10),
				"columns": int(chunk.Columns), "rows": int(chunk.Rows), "modes": chunk.Modes, "data": jsByteArray(chunk.Data),
			})
		}
		return jsObject(map[string]any{"result": jsObject(map[string]any{
			"boundary": strconv.FormatUint(page.Boundary, 10), "next_before": strconv.FormatUint(page.NextBefore, 10),
			"screen": jsByteArray(page.Screen), "chunks": chunks,
		})})
	})
}

// Only authored codes reach the console; remote prose never does.
func browserHistoryFailure(string) (string, string) {
	return "history_unavailable", "Earlier output is not available."
}
