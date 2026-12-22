package mcpcatalog

import (
	"bytes"
	"encoding/json"
	"fmt"

	"github.com/google/jsonschema-go/jsonschema"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// MCP returns the tool as the MCP SDK lists it, with its annotations, so clients ask the person before a
// destructive call.
func (t Tool) MCP() *mcp.Tool {
	return &mcp.Tool{
		Name:        t.Name,
		Title:       t.Title,
		Description: t.Description,
		InputSchema: t.InputSchema,
		Annotations: &mcp.ToolAnnotations{
			Title:           t.Title,
			ReadOnlyHint:    t.ReadOnly,
			DestructiveHint: &t.Destructive,
			IdempotentHint:  t.Idempotent,
			OpenWorldHint:   &t.OpenWorld,
		},
	}
}

// Arguments checks raw call arguments against the tool's input schema and returns them as an object. The SDK does
// not validate tools added with Server.AddTool, so without this a misspelled or wrongly typed argument would reach
// the command as its zero value (netbird management/internals/modules/mcpapi/dispatch.go validateArguments).
func (t Tool) Arguments(raw json.RawMessage) (map[string]any, error) {
	var schema jsonschema.Schema
	if err := json.Unmarshal(t.InputSchema, &schema); err != nil {
		return nil, fmt.Errorf("input schema of %s: %w", t.Name, err)
	}
	resolved, err := schema.Resolve(nil)
	if err != nil {
		return nil, fmt.Errorf("input schema of %s: %w", t.Name, err)
	}
	args := map[string]any{}
	// Absent and null arguments both mean none.
	if trimmed := bytes.TrimSpace(raw); len(trimmed) > 0 && !bytes.Equal(trimmed, []byte("null")) {
		var value any // numbers decode as float64, as the schema validator expects
		if err := json.Unmarshal(trimmed, &value); err != nil {
			return nil, fmt.Errorf("arguments must be a JSON object: %w", err)
		}
		object, ok := value.(map[string]any)
		if !ok {
			return nil, fmt.Errorf("arguments must be a JSON object")
		}
		args = object
	}
	if err := resolved.Validate(args); err != nil {
		return nil, fmt.Errorf("invalid arguments: %w", err)
	}
	return args, nil
}
