package main

import (
	"context"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/diagnostics/diagnosticstest"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
)

func TestAFailedMCPToolIsInTheBundle(t *testing.T) {
	session := mcpTestSession(t, mcpTestServer(t, "exec"), mcpOptions{})
	events := diagnosticstest.Capture(t)
	if text, failed := mcpTestCall(t, session, "exec", map[string]any{"machines": []string{"nowhere"}, "command": "x"}); !failed {
		t.Fatalf("the call worked: %s", text)
	}
	diagnosticstest.Wants(t, events(), `"category":"mcp_tool"`, `"code":"command_failed"`, `"cause":`)
}

func TestOnlySSHsOwnExitIsRecorded(t *testing.T) {
	events := diagnosticstest.Capture(t)
	observeSSHFailure(context.Background(), nil, "pb", "scp", managedssh.NativeExitError{Code: 3})
	if got := events(); got != "" {
		t.Fatalf("a remote command's exit status was recorded: %s", got)
	}
	observeSSHFailure(context.Background(), nil, "pb", "ssh", managedssh.NativeExitError{Code: 255})
	diagnosticstest.Wants(t, events(), `"operation":"ssh"`, `"category":"ssh_exit"`, `"code":"managed_ssh_failed"`)
}
