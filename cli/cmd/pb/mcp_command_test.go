package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/shared/tunnelv1"
	"github.com/spf13/cobra"
)

func validMCPServer() api.MCPServer {
	return api.MCPServer{Schema: tunnelv1.MCPServerSchema, ID: "tun_1", Name: "docs", AccountID: "acc_1", MachineID: "host_1", AccessMode: "private",
		DesiredState: "active", SummaryCode: "ready", URL: "https://docs.tunnels.example.test/mcp", Path: "/mcp", OriginPort: 3000, CanManage: true,
		Generation: 2, ETag: `"mcp:tun_1:2"`, CreatedAt: time.Unix(1, 0).UTC(), UpdatedAt: time.Unix(2, 0).UTC()}
}

// mcpAPIFixture serves the MCP server endpoints for one server and records each PATCH body's allowed_tools.
func mcpAPIFixture(t *testing.T, server api.MCPServer, patched *[]string, more http.HandlerFunc) tunnelDependencies {
	t.Helper()
	return tunnelCommandFixture(t, func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/mcp-servers":
			if r.URL.Query().Get("limit") == "" {
				t.Errorf("list without a limit: %s", r.URL.RawQuery)
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": api.MCPServerPage{Items: []api.MCPServer{server}, Total: 1}})
		case r.Method == http.MethodGet && r.URL.Path == "/v1/mcp-servers/tun_1":
			w.Header().Set("ETag", server.ETag)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": server})
		case r.Method == http.MethodPatch && r.URL.Path == "/v1/mcp-servers/tun_1":
			var body map[string]json.RawMessage
			if err := json.NewDecoder(r.Body).Decode(&body); err != nil || len(body) != 1 {
				t.Errorf("patch body %v: %v", body, err)
			}
			if r.Header.Get("If-Match") != server.ETag || r.Header.Get("Idempotency-Key") != "idem_test" {
				t.Errorf("patch headers = %#v", r.Header)
			}
			*patched = append(*patched, string(body["allowed_tools"]))
			_ = json.Unmarshal(body["allowed_tools"], &server.AllowedTools)
			_ = json.NewEncoder(w).Encode(map[string]any{"data": server})
		case more != nil:
			more(w, r)
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
			w.WriteHeader(http.StatusNotFound)
		}
	})
}

func runMCP(t *testing.T, deps tunnelDependencies, args ...string) (string, error) {
	t.Helper()
	var output bytes.Buffer
	command := mcpCobraCommand()
	command.SetOut(&output)
	command.SetErr(io.Discard)
	command.SetArgs(args)
	err := command.ExecuteContext(deps.context(t.Context()))
	return output.String(), err
}

func TestMCPPublishSendsTheSpecAndNamesBothWaysIn(t *testing.T) {
	var body map[string]json.RawMessage
	deps := tunnelCommandFixture(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/v1/tunnels" || r.Header.Get("Idempotency-Key") != "idem_test" {
			t.Fatalf("request = %s %s %v", r.Method, r.URL.Path, r.Header)
		}
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			t.Fatal(err)
		}
		value := validCommandTunnel()
		value.Name = "docs"
		_ = json.NewEncoder(w).Encode(map[string]any{"data": api.TunnelMutation{Tunnel: value, Operation: validCommandOperation("tunnel", value.ID)}})
	})
	out, err := runMCP(t, deps, "publish", "docs", "--port", "3000", "--path", "/mcp", "--team", "--allow-tool", "search", "--allow-tool", "fetch")
	if err != nil {
		t.Fatal(err)
	}
	for field, want := range map[string]string{"name": `"docs"`, "access_mode": `"team"`, "origin": `{"scheme":"http","address":"127.0.0.1:3000"}`, "mcp": `{"path":"/mcp","allowed_tools":["search","fetch"]}`} {
		if string(body[field]) != want {
			t.Errorf("%s = %s, want %s", field, body[field], want)
		}
	}
	for _, want := range []string{"Published MCP server docs (tun_1)", "pb mcp connect docs (end-to-end encrypted, uses your pb sign-in)",
		"https://123e4567-e89b-42d3-a456-426614174000.tunnels.example.test/mcp (HTTPS with OAuth; TLS ends at Paperboat's edge, so this path is not end-to-end encrypted)", "Tools: 2 allowed"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
}

func TestMCPPublishIsPrivateWithEveryToolByDefaultAndJSON(t *testing.T) {
	var body map[string]json.RawMessage
	deps := tunnelCommandFixture(t, func(w http.ResponseWriter, r *http.Request) {
		_ = json.NewDecoder(r.Body).Decode(&body)
		value := validCommandTunnel()
		value.Name = "docs"
		_ = json.NewEncoder(w).Encode(map[string]any{"data": api.TunnelMutation{Tunnel: value, Operation: validCommandOperation("tunnel", value.ID)}})
	})
	out, err := runMCP(t, deps, "publish", "docs", "--from", "http://127.0.0.1:8808", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if string(body["access_mode"]) != `"private"` || string(body["mcp"]) != `{"path":"/mcp","allowed_tools":null}` {
		t.Fatalf("body = %v", body)
	}
	var result struct {
		Kind   string     `json:"kind"`
		Tunnel api.Tunnel `json:"tunnel"`
	}
	if err := json.Unmarshal([]byte(out), &result); err != nil || result.Kind != "mcp_publish" || result.Tunnel.ID != "tun_1" {
		t.Fatalf("output %q: %v", out, err)
	}
}

func TestMCPPublishRefusesBeforeAnyRequest(t *testing.T) {
	for name, c := range map[string]struct {
		args []string
		want string
	}{
		"no origin":    {[]string{"publish", "docs"}, "exactly one of --port or --from"},
		"tcp origin":   {[]string{"publish", "docs", "--from", "tcp://127.0.0.1:5432"}, "speaks HTTP"},
		"relative":     {[]string{"publish", "docs", "--port", "3000", "--path", "mcp"}, "--path must start with /"},
		"query":        {[]string{"publish", "docs", "--port", "3000", "--path", "/mcp?x=1"}, "--path must start with /"},
		"bad tool":     {[]string{"publish", "docs", "--port", "3000", "--allow-tool", "two words"}, "--allow-tool names"},
		"repeat tool":  {[]string{"publish", "docs", "--port", "3000", "--allow-tool", "a", "--allow-tool", "a"}, "--allow-tool names"},
		"no public":    {[]string{"publish", "docs", "--port", "3000", "--public"}, "unknown flag"},
		"bad name":     {[]string{"publish", "bad name!", "--port", "3000"}, "name must be"},
		"private flag": {[]string{"publish", "docs", "--port", "3000", "--private"}, "unknown flag"},
	} {
		t.Run(name, func(t *testing.T) {
			requests := 0
			deps := tunnelCommandFixture(t, func(http.ResponseWriter, *http.Request) { requests++ })
			_, err := runMCP(t, deps, c.args...)
			if err == nil || !strings.Contains(err.Error(), c.want) || requests != 0 {
				t.Fatalf("err = %v, requests = %d", err, requests)
			}
		})
	}
}

func TestMCPListShowsTheTableAndJSON(t *testing.T) {
	var none []string
	server := validMCPServer()
	server.AllowedTools = []string{"search"}
	deps := mcpAPIFixture(t, server, &none, nil)
	out, err := runMCP(t, deps, "list")
	if err != nil {
		t.Fatal(err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || strings.Join(strings.Fields(lines[0]), " ") != "NAME MACHINE ACCESS TOOLS URL" ||
		strings.Join(strings.Fields(lines[1]), " ") != "docs host_1 private 1 allowed https://docs.tunnels.example.test/mcp" {
		t.Fatalf("table = %q", out)
	}
	out, err = runMCP(t, deps, "list", "--json")
	var page api.MCPServerPage
	if err != nil || json.Unmarshal([]byte(out), &page) != nil || len(page.Items) != 1 || page.Items[0].ID != "tun_1" || page.Total != 1 {
		t.Fatalf("json = %q: %v", out, err)
	}
}

func TestMCPToolsShowsAndChangesTheAllowlistWithTheETag(t *testing.T) {
	var patched []string
	deps := mcpAPIFixture(t, validMCPServer(), &patched, nil)
	out, err := runMCP(t, deps, "tools", "docs")
	if err != nil || !strings.Contains(out, "may call every tool of docs") || len(patched) != 0 {
		t.Fatalf("show = %q, %v, patched %v", out, err, patched)
	}
	out, err = runMCP(t, deps, "tools", "docs", "--allow", "search", "--allow", "fetch")
	if err != nil || !strings.Contains(out, "Updated. Agents may call only these tools of docs: search, fetch") {
		t.Fatalf("set = %q, %v", out, err)
	}
	out, err = runMCP(t, deps, "tools", "docs", "--allow-all", "--json")
	var server api.MCPServer
	if err != nil || json.Unmarshal([]byte(out), &server) != nil || server.AllowedTools != nil {
		t.Fatalf("allow-all = %q, %v", out, err)
	}
	if strings.Join(patched, "|") != `["search","fetch"]|null` {
		t.Fatalf("patched = %v", patched)
	}
}

func TestMCPToolsRefusesWithoutManageOrWithBadNames(t *testing.T) {
	var patched []string
	server := validMCPServer()
	server.CanManage = false
	deps := mcpAPIFixture(t, server, &patched, nil)
	if _, err := runMCP(t, deps, "tools", "docs", "--allow", "search"); err == nil || !strings.Contains(err.Error(), "not change its tools") {
		t.Fatalf("err = %v", err)
	}
	if _, err := runMCP(t, deps, "tools", "docs", "--allow", "a b"); err == nil || !strings.Contains(err.Error(), "--allow names") {
		t.Fatalf("err = %v", err)
	}
	if _, err := runMCP(t, deps, "tools", "docs", "--allow", "a", "--allow-all"); err == nil {
		t.Fatal("--allow with --allow-all was accepted")
	}
	if len(patched) != 0 {
		t.Fatalf("patched = %v", patched)
	}
}

func TestMCPStopAsksThenDeletesTheTunnelWithItsETag(t *testing.T) {
	var none []string
	deletes := 0
	deps := mcpAPIFixture(t, validMCPServer(), &none, func(w http.ResponseWriter, r *http.Request) {
		tunnel := validCommandTunnel()
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/v1/tunnels/tun_1":
			w.Header().Set("ETag", tunnel.ETag)
		case r.Method == http.MethodDelete && r.URL.Path == "/v1/tunnels/tun_1":
			deletes++
			if r.Header.Get("If-Match") != tunnel.ETag {
				t.Errorf("If-Match = %q", r.Header.Get("If-Match"))
			}
			tunnel.DesiredState = "deleted"
		default:
			t.Errorf("unexpected request %s %s", r.Method, r.URL)
		}
		_ = json.NewEncoder(w).Encode(map[string]any{"data": tunnel})
	})
	if _, err := runMCP(t, deps, "stop", "docs"); err == nil || deletes != 0 {
		t.Fatalf("stop without --yes: %v, deletes %d", err, deletes)
	}
	out, err := runMCP(t, deps, "stop", "docs", "--yes")
	if err != nil || deletes != 1 || !strings.Contains(out, "Stopped MCP server docs; status: deleted") {
		t.Fatalf("stop = %q, %v, deletes %d", out, err, deletes)
	}
}

func TestMCPStopRefusesWhenTheCallerCannotManageIt(t *testing.T) {
	var none []string
	server := validMCPServer()
	server.CanManage = false
	deps := mcpAPIFixture(t, server, &none, nil)
	if _, err := runMCP(t, deps, "stop", "docs", "--yes"); err == nil || !strings.Contains(err.Error(), "not stop it") {
		t.Fatalf("err = %v", err)
	}
}

func TestMCPSelectorMustMatchExactlyOneServer(t *testing.T) {
	var none []string
	server := validMCPServer()
	deps := mcpAPIFixture(t, server, &none, nil)
	var apiErr *api.APIError
	if _, err := runMCP(t, deps, "tools", "other"); !errors.As(err, &apiErr) || apiErr.Code != "mcp_server_not_found" {
		t.Fatalf("err = %v", err)
	}
	if out, err := runMCP(t, deps, "tools", "tun_1"); err != nil || !strings.Contains(out, "docs") {
		t.Fatalf("by id: %q, %v", out, err)
	}
}

func TestMCPConnectProxiesTheServersMachinePortAndPrintsItsLocalURL(t *testing.T) {
	var none []string
	backend := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { _, _ = io.WriteString(w, "mcp "+r.URL.Path) }))
	t.Cleanup(backend.Close)
	runtime := &accessMachineTestRuntime{dial: func(ctx context.Context) (net.Conn, error) {
		return (&net.Dialer{}).DialContext(ctx, "tcp", backend.Listener.Addr().String())
	}}
	var selector string
	var port int
	deps := mcpAPIFixture(t, validMCPServer(), &none, nil)
	ctx := withAccessDependencies(deps.context(t.Context()), func(d *accessDependencies) {
		d.machineRuntime = func(_ *cobra.Command, s string, p int) (accessMachineRuntime, string, error) {
			selector, port = s, p
			return runtime, "machine_01", nil
		}
	})
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	lines := make(chan string, 1)
	command := mcpCobraCommand()
	command.SetOut(accessMachineOutput{line: lines})
	command.SetErr(io.Discard)
	command.SetArgs([]string{"connect", "docs", "--json"})
	done := make(chan error, 1)
	go func() { done <- command.ExecuteContext(ctx) }()
	var line string
	select {
	case line = <-lines:
	case err := <-done:
		t.Fatalf("connect ended early: %v", err)
	case <-time.After(10 * time.Second):
		t.Fatal("connect did not open its listener")
	}
	var result mcpConnectResult
	if err := json.Unmarshal([]byte(line), &result); err != nil || result.ServerID != "tun_1" || !strings.HasPrefix(result.URL, "http://127.0.0.1:") || !strings.HasSuffix(result.URL, "/mcp") {
		t.Fatalf("result = %q: %v", line, err)
	}
	response, err := (&http.Client{Transport: &http.Transport{DisableKeepAlives: true}}).Get(result.URL)
	if err != nil {
		t.Fatal(err)
	}
	body, _ := io.ReadAll(response.Body)
	_ = response.Body.Close()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("connect ended with %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("connect did not stop on cancel")
	}
	// Read after the command ended: the dial and the runtime lookup ran on its goroutines.
	runtime.mu.Lock()
	defer runtime.mu.Unlock()
	if string(body) != "mcp /mcp" || selector != "host_1" || port != 3000 || runtime.machine != "machine_01" || runtime.port != 3000 {
		t.Fatalf("body %q, selector %q, port %d, dialed %q:%d", body, selector, port, runtime.machine, runtime.port)
	}
}

func TestMCPConnectRefusesAStoppedServerAndABadListenAddress(t *testing.T) {
	var none []string
	server := validMCPServer()
	server.DesiredState = "paused"
	deps := mcpAPIFixture(t, server, &none, nil)
	if _, err := runMCP(t, deps, "connect", "docs"); err == nil || !strings.Contains(err.Error(), "paused") {
		t.Fatalf("paused: %v", err)
	}
	if _, err := runMCP(t, deps, "connect", "docs", "--listen", "localhost:0"); err == nil || !strings.Contains(err.Error(), "--listen") {
		t.Fatalf("listen: %v", err)
	}
}
