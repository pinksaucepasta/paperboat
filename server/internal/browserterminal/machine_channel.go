package browserterminal

import (
	"context"
	"errors"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/admission"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/usermachines"
	"github.com/pinksaucepasta/paperboat/shared/machinechannel"
)

// MachineChannelAuthorizer resolves the console's encrypted channel to one machine.
type MachineChannelAuthorizer interface {
	ResolveMachineChannel(ctx context.Context, userID, machineID string) (Decision, error)
}

// IssueMachine issues a single-use ticket bound to the user, their browser session and key, and one machine.
func (g *Gateway) IssueMachine(ctx context.Context, userID, browserSessionID, machineID, origin, browserPublicKeySHA256 string) (Ticket, string, Decision, error) {
	return g.issue(ctx, Ticket{UserID: userID, BrowserSessionID: browserSessionID, MachineID: machineID, Role: machinechannel.Role, Origin: origin, BrowserPublicKeySHA256: browserPublicKeySHA256})
}

// ResolveMachineChannel joins what userID may do on the machine with the machine's browser route. The channel has no
// generation to fence: the edge's control connection resolves it again while it is open, and closes it when the answer
// changes.
func (a MachineAuthorizer) ResolveMachineChannel(ctx context.Context, userID, machineID string) (Decision, error) {
	if a.Service == nil {
		return Decision{}, ErrHostUnavailable
	}
	channel, err := a.Service.ResolveMachineChannel(ctx, userID, machineID)
	if errors.Is(err, usermachines.ErrNotFound) {
		return Decision{}, ErrForbidden
	}
	if err != nil {
		return Decision{}, err
	}
	route, err := a.Service.ResolveMachineBrowserRoute(ctx, machineID)
	if err != nil {
		if errors.Is(err, usermachines.ErrMachineCapabilityUnavailable) {
			return Decision{}, ErrHostUnavailable
		}
		return Decision{}, err
	}
	return Decision{UserID: userID, OwnerAccountID: channel.OwnerAccountID, WorkspaceID: channel.WorkspaceID, MachineID: route.MachineID, Inbox: channel.Inbox, EnvironmentID: route.EnvironmentID,
		HostWSSURL: route.HostWSSURL, EdgeNodeID: route.EdgeNodeID, EdgeProcessEpoch: route.EdgeProcessEpoch, Role: machinechannel.Role, PolicyGeneration: 1}, nil
}

// admitMachineEdge mints the channel's machine credential, with the scopes the decision allows. The edge hub key is
// the attachment ID.
func (g *Gateway) admitMachineEdge(ticket Ticket, decision Decision, attachmentID string) (edgeAdmission, error) {
	jti, err := secureID("token")
	if err != nil {
		return edgeAdmission{}, err
	}
	issuer, err := admission.New(g.Signer, g.AdmissionLifetime)
	if err != nil {
		return edgeAdmission{}, err
	}
	credential, err := issuer.Issue(mint.CredentialInput{Issuer: g.Issuer, Audience: "paperboat-machine", Subject: ticket.UserID, JTI: jti, IssuedAt: time.Now().UTC(),
		CredentialClass: machinechannel.CredentialClass, Scopes: machinechannel.Scopes(decision.Inbox), EnvironmentID: decision.EnvironmentID, AccountID: ticket.UserID, UserID: ticket.UserID,
		MachineID: decision.MachineID, BrowserAttachmentID: attachmentID, BrowserPublicKeySHA256: ticket.BrowserPublicKeySHA256})
	if err != nil {
		return edgeAdmission{}, err
	}
	return edgeAdmission{Ticket: ticket, Decision: decision, Credential: credential.Token, AttachmentID: attachmentID}, nil
}
