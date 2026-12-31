package server

import (
	"context"
	"encoding/json"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/operation"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/shared/diagnosticlog"
)

// A create runs under the server's context, not its connection's, so a slow launch finishes after its requester
// gave up: the control plane's create call (helperruntime CreateTerminal) times out and closes its connection, the
// user's close and delete then find nothing on the host, and the late shell runs with no session record (F21-164: 34
// after 100 slow opens on a loaded host). A fresh shell whose create answer cannot be delivered is closed again: the
// requester never learned of it, and a retry of the same create starts it again (create-or-get), so nothing is lost.
// A delivered create stays, attached or not: the control plane owns it from then on.
// An answer written just as the requester's deadline passes counts as delivered, and is no lost shell either: the
// server's record exists before the create, it retries a create that failed on its side (create-or-get finds this
// shell), and this machine's report of its sessions then closes or deletes one whose record says so
// (RecordTerminalStates in server/internal/usermachines).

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
