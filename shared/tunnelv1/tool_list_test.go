package tunnelv1

import (
	"encoding/json"
	"testing"
)

func TestToolListKeepsEveryToolApartFromNoTool(t *testing.T) {
	for _, tc := range []struct {
		tools ToolList
		want  string
	}{{nil, `{"path":"/mcp","allowed_tools":null}`}, {ToolList{}, `{"path":"/mcp","allowed_tools":[]}`}, {ToolList{"read"}, `{"path":"/mcp","allowed_tools":["read"]}`}} {
		got, err := json.Marshal(MCP{Path: "/mcp", AllowedTools: tc.tools})
		if err != nil || string(got) != tc.want {
			t.Fatalf("got %s %v, want %s", got, err, tc.want)
		}
		var back MCP
		if err := json.Unmarshal(got, &back); err != nil || (back.AllowedTools == nil) != (tc.tools == nil) {
			t.Fatalf("round trip of %s: %+v %v", got, back, err)
		}
	}
}
