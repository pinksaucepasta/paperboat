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
		"ro and dest": `[{"name":"a","command":["a"],"input_schema":{"type":"object"},"timeout_seconds":1,"read_only":true,"destructive":true}]`,
	} {
		if _, err := Parse([]byte(doc)); err == nil {
			t.Errorf("%s: Parse accepted a broken catalog", name)
		}
	}
}
