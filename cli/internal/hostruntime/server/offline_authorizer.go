package server

import (
	"context"
	clientapi "github.com/pinksaucepasta/paperboat/shared/client/api"
	"github.com/pinksaucepasta/paperboat/shared/serverclock"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/protocol"
)

// OfflinePeerConn is a native stream the host admitted from its own signed session scope while
// the client could not reach Paperboat (F21-11). The stream carries no server credential, so its
// requests are authorized from the admitted peer instead.
type OfflinePeerConn interface {
	OfflinePeer() (accountID, endpointID, consumer, operationID string, deadline time.Time)
}

// offlineAuthorizer admits only the one session the stream was opened for: a new terminal session
// owned by the peer, named by the operation, or the one exec operation. Nothing else (other
// sessions, file transfers, temporary tunnels, ENV) is offline.
type offlineAuthorizer struct {
	accountID, endpointID, consumer, operationID string
	workspace                                    string
	deadline                                     time.Time
	offline                                      bool
}

func newOfflineAuthorizer(conn OfflinePeerConn) (*offlineAuthorizer, error) {
	accountID, endpointID, consumer, operationID, deadline := conn.OfflinePeer()
	if accountID == "" || endpointID == "" || operationID == "" || consumer != "terminal" && consumer != "exec" {
		return nil, ErrCredentialPolicy
	}
	// A stream admitted from the host's standing rules while Paperboat answers (every exec, F21-11) is not offline.
	offline := true
	if answering, ok := conn.(interface{ PaperboatAnswering() bool }); ok {
		offline = !answering.PaperboatAnswering()
	}
	// The workspace the client asked for; the server checks the actor's grant in it when the host asks for the layers.
	workspace := ""
	if named, ok := conn.(interface{ OfflineWorkspace() string }); ok {
		if workspace = named.OfflineWorkspace(); workspace != "" && !clientapi.ValidWorkspaceSelector(workspace) {
			return nil, ErrCredentialPolicy
		}
	}
	return &offlineAuthorizer{accountID: accountID, endpointID: endpointID, consumer: consumer, operationID: operationID, workspace: workspace, deadline: deadline, offline: offline}, nil
}

func (a *offlineAuthorizer) Authorize(_ context.Context, frame protocol.Frame) (Authorization, error) {
	terminalFrame := frame.Capability == "terminal.v1" || frame.Capability == "health.v1" || frame.Type == "ack" || frame.Type == "detach"
	execFrame := frame.Capability == "exec.v1" && frame.OperationID == a.operationID
	if a.consumer == "terminal" && !terminalFrame || a.consumer == "exec" && !execFrame || serverclock.Now().After(a.deadline) {
		return Authorization{}, ErrCredentialPolicy
	}
	authorization := Authorization{
		JournalBinding: "offline\x00" + a.accountID + "\x00" + a.endpointID + "\x00" + a.operationID,
		UserID:         a.accountID,
		AccountID:      a.accountID,
		ActorAccountID: a.accountID,
		// Empty (no --workspace) binds the machine's own workspace, which the server resolves (and checks the actor against)
		// when the host asks for the layers; a named team is checked there against the actor's grant.
		WorkspaceID: a.workspace,
		ClientID:    a.endpointID,
		OperationID: a.operationID,
		ExpiresAt:   a.deadline,
		Offline:     a.offline,
	}
	if a.consumer == "terminal" {
		authorization.SessionID = a.operationID
		authorization.TerminalRole = TerminalRoleOwner
	}
	return authorization, nil
}
