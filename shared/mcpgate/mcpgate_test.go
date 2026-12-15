package mcpgate

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestCheckAllowsListedToolAndForwardsWhatItChecked(t *testing.T) {
	d, err := Check([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"read","arguments":{"path":"/x"}}}`), []string{"read"})
	if err != nil || d.Refusal != nil || len(d.Calls) != 1 || !d.Calls[0].Allowed || d.Calls[0].Tool != "read" {
		t.Fatalf("decision %+v err %v", d, err)
	}
	var m map[string]any
	if json.Unmarshal(d.Body, &m) != nil || m["params"].(map[string]any)["name"] != "read" {
		t.Fatalf("forwarded body %s", d.Body)
	}
}

func TestCheckRefusesToolNotOnList(t *testing.T) {
	d, err := Check([]byte(`{"jsonrpc":"2.0","id":"a","method":"tools/call","params":{"name":"delete"}}`), []string{"read"})
	if err != nil || d.Body != nil || len(d.Calls) != 1 || d.Calls[0].Allowed {
		t.Fatalf("decision %+v err %v", d, err)
	}
	var r rpcResponse
	if json.Unmarshal(d.Refusal, &r) != nil || string(r.ID) != `"a"` || r.Error.Code != codeRefused {
		t.Fatalf("refusal %s", d.Refusal)
	}
}

func TestCheckNilListAllowsAllEmptyListAllowsNone(t *testing.T) {
	body := []byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"x"}}`)
	if d, _ := Check(body, nil); d.Refusal != nil {
		t.Fatal("nil list refused")
	}
	if d, _ := Check(body, []string{}); d.Refusal == nil {
		t.Fatal("empty list allowed")
	}
}

// The Teleport sanitize.go cases: a confused upstream must never run the denied tool.
func TestCheckNonCanonicalKeysCannotSmuggleADeniedTool(t *testing.T) {
	cases := []string{
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"Name":"denied","name":"allowed"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","Params":{"name":"denied"},"params":{"name":"allowed"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"ping","Method":"tools/call","params":{"name":"denied"}}`,
		`{"jsonrpc":"2.0","ID":1,"id":2,"method":"tools/call","params":{"name":"allowed"}}`,
		`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"denied","name":"allowed"}}`,
	}
	for _, c := range cases {
		d, err := Check([]byte(c), []string{"allowed"})
		if err != nil {
			t.Fatalf("%s: %v", c, err)
		}
		if d.Refusal != nil {
			continue
		}
		var forwarded struct {
			Method string `json:"method"`
			Params struct {
				Name string `json:"name"`
			} `json:"params"`
		}
		if err := json.Unmarshal(d.Body, &forwarded); err != nil || (forwarded.Method == "tools/call" && forwarded.Params.Name != "allowed") ||
			strings.Contains(strings.ToLower(string(d.Body)), `"name":"allowed","name"`) {
			t.Fatalf("%s forwarded %s", c, d.Body)
		}
		for _, k := range []string{`"Name"`, `"Params"`, `"Method"`, `"ID"`} {
			if strings.Contains(string(d.Body), k) {
				t.Fatalf("%s kept %s: %s", c, k, d.Body)
			}
		}
	}
}

func TestCheckDuplicateNameIsDecidedOnTheForwardedValue(t *testing.T) {
	d, err := Check([]byte(`{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"allowed","name":"denied"}}`), []string{"allowed"})
	if err != nil {
		t.Fatal(err)
	}
	if d.Refusal == nil && strings.Contains(string(d.Body), "denied") {
		t.Fatalf("checked one name, forwarded another: %s", d.Body)
	}
}

func TestCheckBatchRefusedWhole(t *testing.T) {
	d, err := Check([]byte(`[{"jsonrpc":"2.0","id":1,"method":"tools/call","params":{"name":"ok"}},{"jsonrpc":"2.0","id":2,"method":"tools/call","params":{"name":"no"}},{"jsonrpc":"2.0","method":"notifications/x"}]`), []string{"ok"})
	if err != nil || d.Body != nil || len(d.Calls) != 2 {
		t.Fatalf("decision %+v err %v", d, err)
	}
	var rs []rpcResponse
	if json.Unmarshal(d.Refusal, &rs) != nil || len(rs) != 2 {
		t.Fatalf("refusal %s", d.Refusal)
	}
}

func TestCheckRefusedNotificationStillAnswered(t *testing.T) {
	d, _ := Check([]byte(`{"jsonrpc":"2.0","method":"tools/call","params":{"name":"no"}}`), []string{"ok"})
	if d.Refusal == nil || d.Body != nil {
		t.Fatalf("decision %+v", d)
	}
}

func TestCheckPassesOtherMethodsAndEmptyBodies(t *testing.T) {
	for _, body := range []string{"", `{"jsonrpc":"2.0","id":1,"method":"tools/list"}`, `{"jsonrpc":"2.0","id":1,"result":{}}`} {
		d, err := Check([]byte(body), []string{})
		if err != nil || d.Refusal != nil || len(d.Calls) != 0 {
			t.Fatalf("%q: %+v %v", body, d, err)
		}
	}
}

func TestCheckRejectsMalformed(t *testing.T) {
	for _, body := range []string{`not json`, `[]`, `{"method":"tools/call"}`, `{"method":"tools/call","params":[]}`, `{"method":"tools/call","params":{"name":5}}`, `{"method":7}`, `null`} {
		if _, err := Check([]byte(body), nil); err == nil {
			t.Fatalf("%q accepted", body)
		}
	}
	big := `[` + strings.Repeat(`{"jsonrpc":"2.0","method":"ping"},`, MaxBatch) + `{"jsonrpc":"2.0","method":"ping"}]`
	if _, err := Check([]byte(big), nil); err == nil {
		t.Fatal("oversized batch accepted")
	}
}

func TestValidTools(t *testing.T) {
	if ValidTools(nil) != nil || ValidTools([]string{"a.b", "c_d-e"}) != nil {
		t.Fatal("valid list refused")
	}
	for _, bad := range [][]string{{""}, {"a b"}, {"a", "a"}, {strings.Repeat("x", MaxToolName+1)}, {"é"}} {
		if ValidTools(bad) == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}
