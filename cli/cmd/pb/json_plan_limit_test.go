package main

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
)

// R7: `pb … --json` cut a plan-limit refusal at 240 characters ("shows its 1...") and dropped its details. The JSON
// carries the whole message and the limit, plan and usage; other refusals echo no server details; every field the
// error carries is one the cli output contract names.
func TestJSONPlanLimitRefusalCarriesTheWholeMessageAndDetails(t *testing.T) {
	err := &api.APIError{Status: 409, Code: "raw_tunnels_limit_reached", Message: api.RawTunnelsNeedPro,
		Details: map[string]any{"kind": "raw_tunnels", "plan": "free", "limit": float64(0), "used": float64(0), "billing_url": "https://console.example.test/billing", "token": "must-not-appear"}}
	var out bytes.Buffer
	if e := writeCLIJSONErrorWithReference(&out, err, "", "", nil); e != nil {
		t.Fatal(e)
	}
	var envelope struct {
		Error map[string]any `json:"error"`
	}
	if e := json.Unmarshal(out.Bytes(), &envelope); e != nil {
		t.Fatal(e)
	}
	message, _ := envelope.Error["message"].(string)
	if !strings.Contains(message, "`pb resolve <machine>` shows the address, add the port.") || strings.HasSuffix(message, "...") {
		t.Fatalf("message = %q", message)
	}
	details, _ := envelope.Error["details"].(map[string]any)
	if details["plan"] != "free" || details["limit"] != float64(0) || details["kind"] != "raw_tunnels" || details["billing_url"] != "https://console.example.test/billing" || details["token"] != nil {
		t.Fatalf("details = %#v", details)
	}
	if envelope.Error["code"] != "raw_tunnels_limit_reached" || envelope.Error["category"] != "conflict" || envelope.Error["state_changed"] != false {
		t.Fatalf("error = %#v", envelope.Error)
	}

	schemaBytes, e := os.ReadFile(filepath.Join("..", "..", "testdata", "contracts", "schemas", "cli", "output.schema.json"))
	if e != nil {
		t.Fatal(e)
	}
	var schema struct {
		Properties struct {
			Error struct {
				Properties map[string]struct {
					MaxLength  int                        `json:"maxLength"`
					Properties map[string]json.RawMessage `json:"properties"`
				} `json:"properties"`
			} `json:"error"`
		} `json:"properties"`
	}
	if e := json.Unmarshal(schemaBytes, &schema); e != nil {
		t.Fatal(e)
	}
	named := schema.Properties.Error.Properties
	for key := range envelope.Error {
		if _, ok := named[key]; !ok {
			t.Errorf("error.%s is not in the cli output contract", key)
		}
	}
	for key := range details {
		if _, ok := named["details"].Properties[key]; !ok {
			t.Errorf("error.details.%s is not in the cli output contract", key)
		}
	}
	if len([]rune(message)) > named["message"].MaxLength {
		t.Fatalf("message is %d characters, the contract allows %d", len([]rune(message)), named["message"].MaxLength)
	}

	other := classifyCLIJSONError(&api.APIError{Status: 409, Code: "route_conflict", Message: "The route conflicts.", Details: map[string]any{"limit": float64(1)}})
	if other.Details != nil {
		t.Fatalf("a non-plan-limit refusal echoed details: %#v", other.Details)
	}
}
