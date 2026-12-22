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

// InboxStream mints the app's native stream to a machine whose Inbox it manages. It is an app collection credential
// (direction "receive") for a session no files are held for, so the stream reaches the host but no transfer on it; each
// Inbox operation on the stream carries its own single-use Inbox credential (inboxdispatch.Credentials).
func (s *Service) InboxStream(ctx context.Context, userID, appID, machineID string) (AppDeliveryGrant, error) {
	if s.controlSigner == nil {
		return AppDeliveryGrant{}, ErrNotFound
	}
	if err := s.CanManageInbox(ctx, userID, machineID); err != nil {
		return AppDeliveryGrant{}, err
	}
	if app, err := s.appSession(ctx, userID, appID); err != nil {
		return AppDeliveryGrant{}, err
	} else if !app {
		return AppDeliveryGrant{}, ErrNotFound
	}
	machine, err := s.appDeliveryMachine(ctx, userID, machineID)
	if err != nil {
		return AppDeliveryGrant{}, err
	}
	return s.appDeliveryGrant(ctx, userID, machine, newID("inbox"), appID, mint.CredentialInput{SourceMachineID: appID, CLIClientSessionID: appID, TransferDirection: "receive"})
}
