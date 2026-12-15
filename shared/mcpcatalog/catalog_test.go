package mcpcatalog

import (
	"encoding/json"
	"testing"
)

func TestEmbeddedCatalogParses(t *testing.T) {
	tools, err := Tools()
	if err != nil {
		t.Fatal(err)
	}
	for _, tool := range tools {
		var schema map[string]any
		if err := json.Unmarshal(tool.InputSchema, &schema); err != nil || schema["type"] != "object" {
			t.Fatalf("tool %s: input schema is not a JSON object schema: %v", tool.Name, err)
		}
		if got, ok := Lookup(tool.Name); !ok || got.Name != tool.Name {
			t.Fatalf("Lookup(%q) = %v, %v", tool.Name, got.Name, ok)
		}
	}
}

func TestParseRefusesBrokenCatalogs(t *testing.T) {
	for name, doc := range map[string]string{
		"duplicate":   `[{"name":"a","command":["a"],"input_schema":{"type":"object"},"timeout_seconds":1},{"name":"a","command":["a"],"input_schema":{"type":"object"},"timeout_seconds":1}]`,
		"no timeout":  `[{"name":"a","command":["a"],"input_schema":{"type":"object"}}]`,
		"no command":  `[{"name":"a","input_schema":{"type":"object"},"timeout_seconds":1}]`,
		"ro and dest": `[{"name":"a","command":["a"],"input_schema":{"type":"object"},"timeout_seconds":1,"toolset":"x","read_only":true,"destructive":true}]`,
		"ro and open": `[{"name":"a","command":["a"],"input_schema":{"type":"object"},"timeout_seconds":1,"toolset":"x","read_only":true,"open_world":true}]`,
		"no toolset":  `[{"name":"a","command":["a"],"input_schema":{"type":"object"},"timeout_seconds":1}]`,
	} {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: Parse accepted a broken catalog", name)
		}
	}
}

func TestArgumentsFollowTheInputSchema(t *testing.T) {
	tool := Tool{Name: "machine_list", Command: []string{"machine", "list"}, TimeoutSeconds: 1, Destructive: true,
		InputSchema: json.RawMessage(`{"type":"object","properties":{"q":{"type":"string"},"limit":{"type":"integer"}},"additionalProperties":false}`)}
	args, err := tool.Arguments(json.RawMessage(`{"q":"studio","limit":5}`))
	if err != nil || args["q"] != "studio" || args["limit"] != float64(5) {
		t.Fatalf("Arguments = %v, %v", args, err)
	}
	if args, err := tool.Arguments(nil); err != nil || len(args) != 0 {
		t.Fatalf("absent arguments = %v, %v", args, err)
	}
	for _, bad := range []string{`{"nope":1}`, `{"limit":"5"}`, `{"limit":1.5}`, `[1]`, `"x"`} {
		if _, err := tool.Arguments(json.RawMessage(bad)); err == nil {
			t.Errorf("Arguments accepted %s", bad)
		}
	}
	listed := tool.MCP()
	if listed.Name != "machine_list" || listed.Annotations.ReadOnlyHint || !*listed.Annotations.DestructiveHint || *listed.Annotations.OpenWorldHint {
		t.Fatalf("MCP() annotations = %+v", listed.Annotations)
	}
}

// TestTierFollowsTheAnnotations: a deleting, overwriting or open-world tool is risky whatever else it says, and only a
// read-only tool is read.
func TestTierFollowsTheAnnotations(t *testing.T) {
	for _, c := range []struct {
		tool Tool
		want Tier
	}{
		{Tool{ReadOnly: true}, TierRead},
		{Tool{}, TierWrite},
		{Tool{Idempotent: true}, TierWrite},
		{Tool{Destructive: true}, TierRisky},
		{Tool{OpenWorld: true}, TierRisky},
		{Tool{ReadOnly: true, OpenWorld: true}, TierRisky},
	} {
		if got := c.tool.Tier(); got != c.want {
			t.Errorf("%+v: tier %d, want %d", c.tool, got, c.want)
		}
	}
}
