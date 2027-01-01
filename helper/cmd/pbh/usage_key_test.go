package main

import (
	"encoding/json"
	"encoding/pem"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
	"github.com/pinksaucepasta/paperboat/helper/internal/selfhost"
)

// A renewal whose answer is lost is tried again with the same key, and the edge signs with the old one until the server has the new one.
func TestARenewalOfTheUsageKeyThatFailsIsTriedAgain(t *testing.T) {
	type checkIn struct {
		Current string `json:"usage_key_id"`
		Next    string `json:"next_usage_key"`
	}
	var seen []checkIn
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var in checkIn
		if err := json.NewDecoder(r.Body).Decode(&in); err != nil {
			t.Error(err)
		}
		seen = append(seen, in)
		data := map[string]any{"update": nil}
		switch len(seen) {
		case 1:
			data["usage_key"] = map[string]any{"renew": true}
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
			return
		case 3:
			data["usage_key"] = map[string]any{"id": "key-2", "public_key": in.Next}
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": data})
	}))
	defer server.Close()

	root := t.TempDir()
	ca := filepath.Join(root, "ca.pem")
	write := func(path, body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write(ca, string(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: server.Certificate().Raw})))
	dir := filepath.Join(root, "node")
	if err := selfhost.Initialize(dir, selfhost.Config{Name: "n", EndpointHost: "203.0.113.10", Listen: "127.0.0.1:38443", ControlCA: ca, Components: []selfhost.Component{
		{Capability: "tunnel", TCPPort: 7272, QUICPort: 7273, Region: "eu", FailureDomain: "203.0.113.10"}}}); err != nil {
		t.Fatal(err)
	}
	statePath := filepath.Join(dir, "selfhost.json")
	raw, err := os.ReadFile(statePath)
	if err != nil {
		t.Fatal(err)
	}
	var state map[string]any
	if err = json.Unmarshal(raw, &state); err != nil {
		t.Fatal(err)
	}
	credential := strings.Repeat("c", 48)
	state["claim"] = selfhost.ClaimRequest{ClaimID: "claim", ScopeType: "account", ScopeID: "bob", ControlURL: server.URL, JWKS: json.RawMessage(`{"keys":[{}]}`), Revocations: json.RawMessage(`{}`),
		Components: []selfhost.RegisteredComponent{{Capability: "tunnel", Registration: selfhost.Registration{InstallationID: "i", NodeID: "node_1", RuntimeCredential: credential, NodeGeneration: 1, UsageKeyID: "key-1", EdgePool: "i"}}}}
	if raw, err = json.Marshal(state); err != nil {
		t.Fatal(err)
	}
	write(statePath, string(raw))
	if _, err = selfhost.SetRoles(dir, false, false); err != nil { // writes the runtime files
		t.Fatal(err)
	}
	if _, err = selfhost.SetRoles(dir, true, false); err != nil {
		t.Fatal(err)
	}

	edgeKey := func() string {
		t.Helper()
		raw, err := os.ReadFile(filepath.Join(dir, "tunnel", "usage.key"))
		if err != nil {
			t.Fatal(err)
		}
		var key struct {
			ID string `json:"key_id"`
		}
		if err = json.Unmarshal(raw, &key); err != nil {
			t.Fatal(err)
		}
		return key.ID
	}
	roles := make(chan struct{}, 1)
	for i, want := range []string{"key-1", "key-1", "key-2", "key-2"} {
		node, err := containers.OpenUpdateNode(dir)
		if err != nil {
			t.Fatal(err)
		}
		answer, err := node.Check(t.Context(), "1.0.0", nil)
		if (err != nil) != (i == 1) {
			t.Fatalf("check-in %d: %v", i+1, err)
		}
		if err == nil && answer.UsageKey != nil {
			followUsageKey(dir, *answer.UsageKey, roles, io.Discard)
		}
		if got := edgeKey(); got != want {
			t.Fatalf("after check-in %d the edge signs with %s, want %s", i+1, got, want)
		}
	}
	if seen[0] != (checkIn{"key-1", ""}) || seen[1].Next == "" || seen[2] != seen[1] || seen[3] != (checkIn{"key-2", ""}) {
		t.Fatalf("the node sent %+v", seen)
	}
	if len(roles) != 1 {
		t.Fatal("the edge was not restarted with its new key")
	}
}
