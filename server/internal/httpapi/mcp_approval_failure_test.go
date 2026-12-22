package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/server/internal/mcpauth"
	"github.com/pinksaucepasta/paperboat/shared/mcpcatalog"
)

type brokenApprovals struct{ MCPAgents }

func (brokenApprovals) Gate(context.Context, mcpauth.Grant, string, string, json.RawMessage) (mcpauth.GateStatus, string, error) {
	return 0, "", errors.New(`pq: relation "mcp_approvals" on 10.0.0.7 is locked`)
}

// A failure behind the approval check stops the call and tells the agent nothing about the inside of the server.
func TestMCPApprovalFailureStaysInside(t *testing.T) {
	calls := &mcpCalls{agents: brokenApprovals{}}
	refused := calls.approve(t.Context(), mcpauth.Grant{}, mcpcatalog.Tool{Name: "tunnel_delete"}, "Delete it?", nil)
	if refused == nil || refused.code != "approval_unavailable" || strings.Contains(refused.message, "pq") || strings.Contains(refused.message, "10.0.0.7") || !strings.Contains(refused.message, "did not run") {
		t.Fatalf("refusal %+v", refused)
	}
}
