// Package mcpgate checks the MCP JSON-RPC requests a published MCP server receives through Paperboat against the
// server's tool allowlist, on the publishing machine, for both the native (end-to-end) and the edge path.
//
// Copied from Teleport MCP access: a tools/call for a tool not on the list is refused with a JSON-RPC error before
// it reaches the server (~/ref/teleport/lib/srv/mcp/session.go:241), and non-canonical keys ("Name", "Method",
// "Params", "ID") are removed so a server with a case-insensitive decoder cannot run a different tool than the one
// checked (~/ref/teleport/lib/srv/mcp/sanitize.go:40). Unlike Teleport the request is always re-encoded from what was
// checked, so duplicate keys and escaped key spellings ("name") reach the server exactly as the gate read them.
package mcpgate

import (
	"bytes"
	"encoding/json"
	"errors"
	"strings"
)

const (
	// MaxRequestBytes bounds one HTTP request body the gate reads; MCP requests are small JSON documents.
	MaxRequestBytes = 4 << 20
	// MaxBatch bounds the messages of one JSON-RPC batch.
	MaxBatch = 100
	// MaxTools bounds a server's allowlist; MaxToolName one tool name (the MCP spec's 128 characters).
	MaxTools    = 256
	MaxToolName = 128

	methodToolsCall = "tools/call"
	// codeRefused is JSON-RPC "invalid params", the code Teleport answers a denied tool with.
	codeRefused = -32602
	codeInvalid = -32600
)

var (
	ErrInvalidRequest = errors.New("the request is not a valid MCP JSON-RPC message")
	ErrInvalidTools   = errors.New("the allowed tools list is invalid")
)

// Call is one tools/call in a request: the tool and whether the allowlist let it through. Arguments are never kept.
type Call struct {
	Tool    string
	Allowed bool
}

// Decision is the gate's answer for one request body. Body is what to forward when nothing was refused; Refusal is
// the JSON-RPC response to send instead when any call was refused (the whole batch is refused then, so a batch never
// half-runs). Calls lists every tools/call for the audit.
type Decision struct {
	Body    []byte
	Refusal []byte
	Calls   []Call
}

// ValidTools checks an allowlist: at most MaxTools distinct names of 1-MaxToolName printable ASCII characters
// without spaces. A nil list means every tool is allowed; an empty list allows none.
func ValidTools(tools []string) error {
	if len(tools) > MaxTools {
		return ErrInvalidTools
	}
	seen := make(map[string]bool, len(tools))
	for _, tool := range tools {
		if !validToolName(tool) || seen[tool] {
			return ErrInvalidTools
		}
		seen[tool] = true
	}
	return nil
}

func validToolName(tool string) bool {
	if len(tool) == 0 || len(tool) > MaxToolName {
		return false
	}
	for i := 0; i < len(tool); i++ {
		if tool[i] <= ' ' || tool[i] > '~' {
			return false
		}
	}
	return true
}

// Check reads one request body. An empty body (GET, DELETE) passes unchanged. allowed nil allows every tool.
func Check(body []byte, allowed []string) (Decision, error) {
	if len(bytes.TrimSpace(body)) == 0 {
		return Decision{Body: body}, nil
	}
	if len(body) > MaxRequestBytes {
		return Decision{}, ErrInvalidRequest
	}
	trimmed := bytes.TrimSpace(body)
	batch := trimmed[0] == '['
	var raw []json.RawMessage
	if batch {
		if json.Unmarshal(trimmed, &raw) != nil || len(raw) == 0 || len(raw) > MaxBatch {
			return Decision{}, ErrInvalidRequest
		}
	} else {
		raw = []json.RawMessage{trimmed}
	}
	var out Decision
	clean := make([]json.RawMessage, len(raw))
	var ids []json.RawMessage
	refused := false
	for i, message := range raw {
		encoded, id, call, err := checkMessage(message, allowed)
		if err != nil {
			return Decision{}, err
		}
		clean[i] = encoded
		if id != nil {
			ids = append(ids, id)
		}
		if call != nil {
			out.Calls = append(out.Calls, *call)
			refused = refused || !call.Allowed
		}
	}
	if refused {
		out.Refusal = refusal(ids, batch)
		return out, nil
	}
	var err error
	if batch {
		out.Body, err = json.Marshal(clean)
	} else {
		out.Body = clean[0]
	}
	return out, err
}

// checkMessage decodes one JSON-RPC message, drops non-canonical keys and returns it re-encoded, its id (nil for a
// notification) and its tools/call, if it is one.
func checkMessage(message json.RawMessage, allowed []string) (json.RawMessage, json.RawMessage, *Call, error) {
	var fields map[string]json.RawMessage
	if json.Unmarshal(message, &fields) != nil || fields == nil {
		return nil, nil, nil, ErrInvalidRequest
	}
	dropNonCanonical(fields, "jsonrpc", "id", "method", "params")
	var method string
	if m, ok := fields["method"]; ok && json.Unmarshal(m, &method) != nil {
		return nil, nil, nil, ErrInvalidRequest
	}
	var call *Call
	if method == methodToolsCall {
		var params map[string]json.RawMessage
		if json.Unmarshal(fields["params"], &params) != nil || params == nil {
			return nil, nil, nil, ErrInvalidRequest
		}
		dropNonCanonical(params, "name", "arguments")
		var tool string
		if json.Unmarshal(params["name"], &tool) != nil || !validToolName(tool) {
			return nil, nil, nil, ErrInvalidRequest
		}
		call = &Call{Tool: tool, Allowed: allowedTool(allowed, tool)}
		encodedParams, err := json.Marshal(params)
		if err != nil {
			return nil, nil, nil, err
		}
		fields["params"] = encodedParams
	}
	encoded, err := json.Marshal(fields)
	if err != nil {
		return nil, nil, nil, err
	}
	id, ok := fields["id"]
	if !ok || method == "" {
		id = nil // a notification or a response from the client: nothing to answer
	}
	return encoded, id, call, nil
}

func dropNonCanonical(fields map[string]json.RawMessage, canonical ...string) {
	for key := range fields {
		for _, c := range canonical {
			if key != c && strings.EqualFold(key, c) {
				delete(fields, key)
			}
		}
	}
}

func allowedTool(allowed []string, tool string) bool {
	if allowed == nil {
		return true
	}
	for _, a := range allowed {
		if a == tool {
			return true
		}
	}
	return false
}

type rpcError struct {
	Code    int    `json:"code"`
	Message string `json:"message"`
}
type rpcResponse struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id"`
	Error   rpcError        `json:"error"`
}

const refusedMessage = "Paperboat refused this call: the tool is not on this MCP server's allowed list. Ask the server's owner to add it."

func refusal(ids []json.RawMessage, batch bool) []byte {
	responses := make([]rpcResponse, 0, len(ids))
	for _, id := range ids {
		responses = append(responses, rpcResponse{JSONRPC: "2.0", ID: id, Error: rpcError{Code: codeRefused, Message: refusedMessage}})
	}
	if !batch && len(responses) == 1 {
		body, _ := json.Marshal(responses[0])
		return body
	}
	if len(responses) == 0 {
		// Only notifications were refused: JSON-RPC answers none, but the call must still not run.
		body, _ := json.Marshal(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: rpcError{Code: codeRefused, Message: refusedMessage}})
		return body
	}
	body, _ := json.Marshal(responses)
	return body
}

// InvalidResponse is the JSON-RPC answer to a body the gate could not read (ErrInvalidRequest).
func InvalidResponse() []byte {
	body, _ := json.Marshal(rpcResponse{JSONRPC: "2.0", ID: json.RawMessage("null"), Error: rpcError{Code: codeInvalid, Message: "Paperboat did not forward this request: it is not a valid MCP JSON-RPC message."}})
	return body
}
