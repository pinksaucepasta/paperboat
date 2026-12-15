package main

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/modelcontextprotocol/go-sdk/mcp"
	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
)

// mcpTestSession serves the catalog over an in-memory transport, on a config and server that cannot reach anything.
func mcpTestSession(t *testing.T, readOnly bool) *mcp.ClientSession {
	t.Helper()
	dir := t.TempDir()
	server, err := newMCPServer([]string{"--config=" + filepath.Join(dir, "config.json"), "--server=http://127.0.0.1:1"}, readOnly)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	t.Cleanup(cancel)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	serverSession, err := server.Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = serverSession.Close() })
	session, err := mcp.NewClient(&mcp.Implementation{Name: "test", Version: "0"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = session.Close() })
	return session
}

func mcpTestCall(t *testing.T, session *mcp.ClientSession, name string, arguments any) *mcp.CallToolResult {
	t.Helper()
	result, err := session.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: arguments})
	if err != nil {
		t.Fatalf("%s: protocol error (a bad call must be a tool error): %v", name, err)
	}
	return result
}

func mcpResultText(result *mcp.CallToolResult) string {
	var text strings.Builder
	for _, content := range result.Content {
		if part, ok := content.(*mcp.TextContent); ok {
			text.WriteString(part.Text)
		}
	}
	return text.String()
}

func TestMCPServerListsExactlyTheCatalog(t *testing.T) {
	catalog, err := mcpcatalog.Tools()
	if err != nil || len(catalog) == 0 {
		t.Fatalf("catalog: %d tools, %v", len(catalog), err)
	}
	listed, err := mcpTestSession(t, false).ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) != len(catalog) {
		t.Fatalf("listed %d tools, catalog has %d", len(listed.Tools), len(catalog))
	}
	byName := map[string]*mcp.Tool{}
	for _, tool := range listed.Tools {
		byName[tool.Name] = tool
	}
	for _, want := range catalog {
		got := byName[want.Name]
		if got == nil {
			t.Fatalf("tool %s is not listed", want.Name)
		}
		a := got.Annotations
		if a == nil || a.ReadOnlyHint != want.ReadOnly || a.IdempotentHint != want.Idempotent || a.Title != want.Title ||
			a.DestructiveHint == nil || *a.DestructiveHint != want.Destructive || a.OpenWorldHint == nil || *a.OpenWorldHint != want.OpenWorld {
			t.Errorf("tool %s: annotations %+v do not match the catalog", want.Name, a)
		}
		if got.Description != want.Description || got.Title != want.Title {
			t.Errorf("tool %s: title or description differs from the catalog", want.Name)
		}
	}
}

func TestMCPReadOnlyServesOnlyReadOnlyTools(t *testing.T) {
	listed, err := mcpTestSession(t, true).ListTools(context.Background(), nil)
	if err != nil || len(listed.Tools) == 0 {
		t.Fatalf("read-only listing: %d tools, %v", len(listed.Tools), err)
	}
	for _, tool := range listed.Tools {
		if !tool.Annotations.ReadOnlyHint {
			t.Errorf("tool %s is served by --read-only but changes things", tool.Name)
		}
	}
}

func TestMCPToolCallReturnsTheCLIEnvelope(t *testing.T) {
	session := mcpTestSession(t, false)
	ok := mcpTestCall(t, session, "version", map[string]any{})
	if ok.IsError {
		t.Fatalf("version failed: %s", mcpResultText(ok))
	}
	envelope, _ := ok.StructuredContent.(map[string]any)
	if envelope["ok"] != true || envelope["schema_version"] == nil || envelope["data"] == nil {
		t.Fatalf("version envelope = %s", mcpResultText(ok))
	}
	// No login on this config: the failure is the CLI's own JSON error envelope, flagged as a tool error.
	failed := mcpTestCall(t, session, "machine_list", map[string]any{})
	envelope, _ = failed.StructuredContent.(map[string]any)
	if !failed.IsError || envelope["ok"] != false || envelope["error"] == nil {
		t.Fatalf("machine_list without a login: isError=%v text=%s", failed.IsError, mcpResultText(failed))
	}
}

func TestMCPRejectsBadArguments(t *testing.T) {
	session := mcpTestSession(t, false)
	for name, call := range map[string]struct {
		tool      string
		arguments any
	}{
		"unknown property":   {"machine_list", map[string]any{"nope": true}},
		"wrong type":         {"machine_list", map[string]any{"limit": "ten"}},
		"missing required":   {"machine_rename", map[string]any{"machine": "studio"}},
		"argument as a flag": {"machine_rename", map[string]any{"machine": "--yes", "name": "x"}},
		"config override":    {"machine_list", map[string]any{"config": "/etc/passwd"}},
	} {
		if result := mcpTestCall(t, session, call.tool, call.arguments); !result.IsError {
			t.Errorf("%s: %s accepted %v: %s", name, call.tool, call.arguments, mcpResultText(result))
		}
	}
}

// TestMCPToolCallNeverReadsProcessStdin: stdio MCP carries its JSON-RPC on the process stdin, so a command that read
// os.Stdin would swallow the client's next message.
func TestMCPToolCallNeverReadsProcessStdin(t *testing.T) {
	reader, writer, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer reader.Close()
	defer writer.Close()
	original := os.Stdin
	os.Stdin = reader
	defer func() { os.Stdin = original }()
	if _, err := writer.WriteString("next-json-rpc-frame\n"); err != nil {
		t.Fatal(err)
	}
	session := mcpTestSession(t, false)
	for _, name := range []string{"version", "machine_list", "environments", "status", "auth_status"} {
		mcpTestCall(t, session, name, map[string]any{})
	}
	buffer := make([]byte, 64)
	_ = reader.SetReadDeadline(time.Now().Add(2 * time.Second))
	n, err := reader.Read(buffer)
	if err != nil || string(buffer[:n]) != "next-json-rpc-frame\n" {
		t.Fatalf("a tool call consumed the process stdin: read %q, %v", buffer[:n], err)
	}
}

func TestMCPCommandLine(t *testing.T) {
	tool := mcpcatalog.Tool{Command: []string{"exec"}, Args: []string{"machine"}, DashArgs: "argv"}
	got, err := mcpCommandLine(tool, map[string]any{"machine": "studio", "argv": []any{"ls", "-la", "--json"}, "timeout": "5s", "env_file": []any{"a", "b"}, "tty": false, "retries": float64(3)})
	if err != nil {
		t.Fatal(err)
	}
	want := "exec studio --env-file=a --env-file=b --retries=3 --timeout=5s --tty=false --json --no-customization -- ls -la --json"
	if strings.Join(got, " ") != want {
		t.Fatalf("command line = %q, want %q", strings.Join(got, " "), want)
	}
	optional := mcpcatalog.Tool{Command: []string{"x"}, Args: []string{"first", "second"}}
	if _, err := mcpCommandLine(optional, map[string]any{"second": "b"}); err == nil {
		t.Fatal("a later positional without the earlier one was accepted")
	}
}

func TestMCPResultBoundsAndParsesOutput(t *testing.T) {
	var out, errOut mcpBuffer
	out.Write([]byte(`{"ok":true}` + "\n"))
	if result := mcpResult(&out, &errOut, 0, false, 1); result.IsError || result.StructuredContent == nil {
		t.Fatalf("one JSON object: %+v", result)
	}
	var lines mcpBuffer
	lines.Write([]byte(`{"a":1}` + "\n" + `{"b":2}` + "\n"))
	if result := mcpResult(&lines, &errOut, 1, false, 1); !result.IsError || result.StructuredContent != nil {
		t.Fatalf("JSON Lines must stay text and keep the exit status: %+v", result)
	}
	var big mcpBuffer
	big.Write([]byte(strings.Repeat("x", mcpMaxOutput+10)))
	text, truncated := big.text()
	if len(text) != mcpMaxOutput || !truncated {
		t.Fatalf("buffer kept %d bytes, truncated=%v", len(text), truncated)
	}
	if got := mcpResultText(mcpResult(&big, &errOut, 0, false, 1)); !strings.Contains(got, "truncated") {
		t.Fatal("a truncated result does not say so")
	}
}
