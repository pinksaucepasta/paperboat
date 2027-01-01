package server

import (
	"context"
	"encoding/json"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/operation"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// A create runs under the server's context, so a slow launch can finish after its requester gave up,
// leaving a shell with no session record. A fresh shell whose create answer cannot be delivered is
// closed again; retrying the create starts it again. A delivered create stays, attached or not: the
// control plane owns it, and this machine's session report closes or deletes one whose record says so.

// freshTerminalCreate reports the session a terminal create request has just started (not an existing one).
func freshTerminalCreate(frame protocol.Frame, outcome operation.Outcome, replay bool) (string, bool) {
	if frame.Capability != "terminal.v1" || replay {
		return "", false
	}
	var request struct {
		Action string `json:"action"`
	}
	var created struct {
		ID       string `json:"id"`
		Existing bool   `json:"existing"`
	}
	if json.Unmarshal(frame.Payload, &request) != nil || request.Action != "create" || json.Unmarshal(outcome.Result, &created) != nil || created.Existing || created.ID == "" {
		return "", false
	}
	return created.ID, true
}

// closeUndeliveredCreate closes a session whose create answer did not reach its requester, unless someone attached
// it meanwhile.
func (s *Server) closeUndeliveredCreate(sessionID string) {
	terminals, ok := s.config.Handler.(interface {
		CloseUnattendedTerminal(context.Context, string) (session.Snapshot, error)
	})
	if !ok {
		return
	}
	ctx, cancel := context.WithTimeout(s.ctx, s.config.MutationDeadline)
	defer cancel()
	snapshot, err := terminals.CloseUnattendedTerminal(ctx, sessionID)
	diagnosticlog.TryInfo("terminal closed", "stage", "undelivered_create", "state", snapshot.State, "failed", err != nil)
}

// CloseUnattendedTerminal closes a terminal nobody is attached to.
func (d *Dispatcher) CloseUnattendedTerminal(ctx context.Context, sessionID string) (session.Snapshot, error) {
	return d.config.Sessions.CloseUnattended(ctx, sessionID)
}
