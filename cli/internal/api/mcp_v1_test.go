package api

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
)

func mcpTestServer() MCPServer {
	return MCPServer{Schema: tunnelv1.MCPServerSchema, ID: "tun_1", Name: "docs", MachineID: "host_1", AccessMode: "team", DesiredState: "active",
		URL: "https://docs.example.test/mcp", Path: "/mcp", OriginPort: 3000, ETag: `"mcp:tun_1:1"`}
}

func TestCreateTunnelSendsMCPAndRefusesPublic(t *testing.T) {
	var body map[string]json.RawMessage
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		w.WriteHeader(http.StatusInternalServerError) // the request shape is what is under test
	}))
	defer server.Close()
	client := New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
	input := TunnelCreateInput{Name: "docs", AccessMode: "team", Origin: TunnelOriginInput{Scheme: "http", Address: "127.0.0.1:3000"}, MCP: &MCP{Path: "/mcp", AllowedTools: []string{"a"}}}
	_, _ = client.CreateTunnelV1(context.Background(), input, "create_1")
	if string(body["mcp"]) != `{"path":"/mcp","allowed_tools":["a"]}` {
		t.Fatalf("mcp = %s", body["mcp"])
	}
	for name, mutate := range map[string]func(*TunnelCreateInput){
		"public":        func(in *TunnelCreateInput) { in.AccessMode = "public" },
		"default mode":  func(in *TunnelCreateInput) { in.AccessMode = "" },
		"relative path": func(in *TunnelCreateInput) { in.MCP = &MCP{Path: "mcp"} },
		"bad tool":      func(in *TunnelCreateInput) { in.MCP = &MCP{Path: "/mcp", AllowedTools: []string{"a b"}} },
	} {
		bad := input
		mutate(&bad)
		body = nil
		if _, err := client.CreateTunnelV1(context.Background(), bad, "create_1"); err == nil || body != nil {
			t.Errorf("%s: err = %v, request sent = %v", name, err, body != nil)
		}
	}
}

func TestMCPServerRequests(t *testing.T) {
	var requests []string
	var patch map[string]json.RawMessage
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		requests = append(requests, r.Method+" "+r.URL.RequestURI())
		current := mcpTestServer()
		switch r.Method {
		case http.MethodPatch:
			_ = json.NewDecoder(r.Body).Decode(&patch)
			if r.Header.Get("If-Match") != current.ETag {
				t.Errorf("If-Match = %q", r.Header.Get("If-Match"))
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": current})
		case http.MethodGet:
			if r.URL.Path == "/v1/mcp-servers" {
				_ = json.NewEncoder(w).Encode(map[string]any{"data": MCPServerPage{Items: []MCPServer{current}, Total: 1}})
				return
			}
			w.Header().Set("ETag", current.ETag)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": current})
		}
	}))
	defer server.Close()
	client := New(server.URL, config.Credential{AccessToken: "token"}, server.Client())
	if err := client.SetWorkspace("acme"); err != nil {
		t.Fatal(err)
	}
	page, err := client.ListMCPServersV1(context.Background(), "c1", 50, url.Values{"q": {"docs"}, "machine_id": {"host_1"}, "state": {"ignored"}})
	if err != nil || len(page.Items) != 1 {
		t.Fatalf("list: %v %v", page, err)
	}
	if got, err := client.GetMCPServerV1(context.Background(), "tun_1"); err != nil || got.Path != "/mcp" {
		t.Fatalf("get: %v %v", got, err)
	}
	if _, err := client.SetMCPAllowedToolsV1(context.Background(), "tun_1", `"mcp:tun_1:1"`, "key_1", nil); err != nil || string(patch["allowed_tools"]) != "null" {
		t.Fatalf("patch null: %s %v", patch["allowed_tools"], err)
	}
	if _, err := client.SetMCPAllowedToolsV1(context.Background(), "tun_1", `"mcp:tun_1:1"`, "key_1", []string{}); err != nil || string(patch["allowed_tools"]) != "[]" {
		t.Fatalf("patch empty: %s %v", patch["allowed_tools"], err)
	}
	if _, err := client.SetMCPAllowedToolsV1(context.Background(), "tun_1", `"mcp:tun_1:1"`, "key_1", []string{"a", "a"}); err == nil {
		t.Fatal("duplicate tools were sent")
	}
	list := requests[0]
	for _, want := range []string{"cursor=c1", "limit=50", "q=docs", "machine_id=host_1", "workspace=acme"} {
		if !strings.Contains(list, want) {
			t.Errorf("list %q lacks %s", list, want)
		}
	}
	if strings.Contains(list, "state=") {
		t.Errorf("list %q sent an unknown filter", list)
	}
}

func TestMCPServerResponsesAreChecked(t *testing.T) {
	for name, mutate := range map[string]func(*MCPServer){
		"schema":     func(s *MCPServer) { s.Schema = "x" },
		"port":       func(s *MCPServer) { s.OriginPort = 0 },
		"path":       func(s *MCPServer) { s.Path = "mcp" },
		"tools":      func(s *MCPServer) { s.AllowedTools = []string{"a b"} },
		"no machine": func(s *MCPServer) { s.MachineID = "" },
	} {
		s := mcpTestServer()
		mutate(&s)
		if validateMCPServer(s) == nil {
			t.Errorf("%s: an unsafe server was accepted", name)
		}
	}
	if validateMCPServer(mcpTestServer()) != nil {
		t.Fatal("a valid server was refused")
	}
}
