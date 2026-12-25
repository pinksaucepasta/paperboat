package usermachines

import (
	"context"

	"github.com/pinksaucepasta/paperboat/server/internal/mint"
	"github.com/pinksaucepasta/paperboat/server/internal/teaminbox"
)

// UploadHeldFiles mints the sender's upload of a held send's sealed parts into the spool of the machine that keeps them.
func (s *Service) UploadHeldFiles(ctx context.Context, userID, cliClientSessionID, requestID string) (AppDeliveryGrant, error) {
	if s.teamInbox == nil {
		return AppDeliveryGrant{}, ErrNotFound
	}
	leg, err := s.teamInbox.UploadHeld(ctx, userID, requestID)
	if err != nil {
		return AppDeliveryGrant{}, err
	}
	return s.heldFilesGrant(ctx, userID, cliClientSessionID, requestID, leg)
}

// PushHeldFiles mints the hand-over of those parts from holder to the computer they are for. It is the one place that
// says who opens that connection: the person signed in to pb on holder, who must be allowed to send files to the computer.
// The send, its approval and its records stay the sender's; the parts are sealed for the computer.
func (s *Service) PushHeldFiles(ctx context.Context, userID, cliClientSessionID, holder, requestID string) (AppDeliveryGrant, error) {
	if s.teamInbox == nil {
		return AppDeliveryGrant{}, ErrNotFound
	}
	leg, err := s.teamInbox.PushHeld(ctx, holder, cliClientSessionID, requestID)
	if err != nil {
		return AppDeliveryGrant{}, err
	}
	return s.heldFilesGrant(ctx, userID, cliClientSessionID, requestID, leg)
}

// heldFilesGrant lets the signed-in person put the request's parts, and no more, on leg's machine. They are kept there
// under the request's id, never in the Inbox.
func (s *Service) heldFilesGrant(ctx context.Context, userID, cliClientSessionID, requestID string, leg teaminbox.HeldSend) (AppDeliveryGrant, error) {
	if s.controlSigner == nil || cliClientSessionID == "" {
		return AppDeliveryGrant{}, ErrNotFound
	}
	intent := TransferIntent{Mode: mint.TransferModeAutomatic, DeclaredBytes: leg.Bytes}
	if err := s.checkTransferIntent(intent); err != nil {
		return AppDeliveryGrant{}, err
	}
	if err := s.descriptorSourceAllowed(ctx, userID, leg.SourceMachineID, cliClientSessionID, leg.MachineID, "files"); err != nil {
		return AppDeliveryGrant{}, err
	}
	machine, err := s.appDeliveryMachine(ctx, userID, leg.MachineID)
	if err != nil {
		return AppDeliveryGrant{}, err
	}
	grant, err := s.appDeliveryGrant(ctx, userID, machine, requestID, requestID, mint.CredentialInput{SourceMachineID: leg.SourceMachineID, CLIClientSessionID: cliClientSessionID, DeliveryClientID: requestID, TransferMode: intent.Mode, MaxBytes: signedMaxBytes(intent)})
	if err != nil {
		return AppDeliveryGrant{}, err
	}
	grant.MachineID, grant.Descriptor.SourceMachineID = machine.ID, leg.SourceMachineID
	return grant, nil
}
