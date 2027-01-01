package usermachines

import (
	"context"
	"database/sql"
	"errors"

	"github.com/pinksaucepasta/paperboat/server/internal/machineaccess"
	"github.com/pinksaucepasta/paperboat/server/internal/mint"
)

// CanManageInbox says whether the actor may read and delete a machine's Paperboat Inbox: its owner,
// or an owner or admin of the team that owns it, in the selected workspace. File names are private,
// so everyone else (and a machine that does not exist) is ErrNotFound; an API token or recipe session
// also needs files on that machine in its scope or reach. The Inbox itself is never
// stored here: the machine answers live.
func (s *Service) CanManageInbox(ctx context.Context, userID, userMachineID string) error {
	_, teamID := machineaccess.WorkspaceTeam(ctx)
	var found bool
	err := s.db.SQL().QueryRowContext(ctx, `SELECT true FROM user_machines m
 WHERE m.id=$1 AND m.deleted_at IS NULL AND machine_management_allowed($2,m.id)
  AND ($3::text IS NULL OR m.owner_team_id=$3)`, userMachineID, userID, teamID).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return machineaccess.HeldToCredential(ctx, s.db.Queries(), userMachineID, "files")
}

// MachineChannel is what the console's encrypted channel to a machine may carry for one person.
type MachineChannel struct {
	OwnerAccountID string // the machine's account, whose transport root the browser pins
	WorkspaceID    string // the owning team, or the owner's account
	Inbox          bool
}

// ResolveMachineChannel says whether userID may open the console's encrypted channel to a machine, and what for:
// managing its Inbox, or only asking about terminals they can see on it and the names of files they sent or got there
// (each question carries its own grant, TerminalDetailGrants and FileListGrants). Anyone else gets ErrNotFound, as for a machine that does not exist.
func (s *Service) ResolveMachineChannel(ctx context.Context, userID, machineID string) (MachineChannel, error) {
	channel := MachineChannel{Inbox: true}
	err := s.CanManageInbox(ctx, userID, machineID)
	if errors.Is(err, ErrNotFound) {
		channel.Inbox = false
		closed := false
		visible, _, listErr := s.TerminalSessionInventory(ctx, userID, InventoryOptions{Limit: maximumTerminalCatalog, MachineID: machineID, Closed: &closed})
		if listErr != nil {
			return MachineChannel{}, listErr
		}
		names := false
		if len(visible) == 0 {
			if names, listErr = s.namesFilesOf(ctx, userID, machineID); listErr != nil {
				return MachineChannel{}, listErr
			}
		}
		if len(visible) > 0 || names {
			err = nil
		}
	}
	if err != nil {
		return MachineChannel{}, err
	}
	err = s.db.SQL().QueryRowContext(ctx, `SELECT user_id,coalesce(owner_team_id,user_id) FROM user_machines WHERE id=$1 AND deleted_at IS NULL`, machineID).
		Scan(&channel.OwnerAccountID, &channel.WorkspaceID)
	if errors.Is(err, sql.ErrNoRows) {
		return MachineChannel{}, ErrNotFound
	}
	return channel, err
}

// InboxStream mints the app's native stream to a machine whose Inbox it manages. It is an app collection credential
// (direction "receive") for a session no files are held for, so the stream reaches the host but no transfer on it; each
// Inbox operation on the stream carries its own single-use Inbox credential (inboxdispatch.Credentials).
func (s *Service) InboxStream(ctx context.Context, userID, session, machineID string) (AppDeliveryGrant, error) {
	if s.controlSigner == nil {
		return AppDeliveryGrant{}, ErrNotFound
	}
	if err := s.CanManageInbox(ctx, userID, machineID); err != nil {
		return AppDeliveryGrant{}, err
	}
	phone, err := s.PhoneOf(ctx, userID, session)
	if err != nil {
		return AppDeliveryGrant{}, err
	}
	machine, err := s.appDeliveryMachine(ctx, userID, machineID)
	if err != nil {
		return AppDeliveryGrant{}, err
	}
	return s.appDeliveryGrant(ctx, userID, machine, newID("inbox"), phone, mint.CredentialInput{SourceMachineID: phone, CLIClientSessionID: session, DeliveryClientID: phone, TransferDirection: "receive"})
}
