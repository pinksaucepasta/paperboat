package previewtunnelstore

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/db/dbsqlc"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
)

// ErrPreviewAccessOwnerOnly refuses someone who is not the owner: someone who manages a preview for its account may close it, not open it to more people.
var ErrPreviewAccessOwnerOnly = errors.New("only the preview's own account may open it to more people")

type SetPreviewAccessV1Input struct {
	// ManagementAccountID is who asks; AccountID is whose preview it is.
	ManagementAccountID string
	AccountID           string
	PreviewID           string
	AccessMode          string
	AuditEventID        string
	ActorID             string
	ActorType           string
	CorrelationID       string
	RequestID           string
	SourceMachineID     string
	Now                 time.Time
}

// SetPreviewAccessV1 changes who can open a running preview. The edge learns the new mode from the endpoint row and the
// machine from its previews topic; every sign-in the old mode admitted ends here, so a stricter mode holds at once. The
// lease generation stays: it fences the owner machine's renewals, which this does not concern.
func (s *Store) SetPreviewAccessV1(ctx context.Context, input SetPreviewAccessV1Input) (PreviewLeaseRecord, error) {
	if input.ManagementAccountID == "" || input.AccountID == "" || input.PreviewID == "" || input.Now.IsZero() {
		return PreviewLeaseRecord{}, fmt.Errorf("%w: incomplete preview access change", ErrInvalidInput)
	}
	now := input.Now.UTC()
	var lease PreviewLeaseRecord
	err := s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := teams.Lock(ctx, tx); err != nil {
			return err
		}
		ws, selected := workspace.FromContext(ctx)
		if selected {
			if err := s.authorizeWorkspacePreviewTx(ctx, tx, input.ManagementAccountID, input.PreviewID); err != nil {
				return err
			}
		}
		var previous, state, machine string
		err := tx.QueryRow(ctx, `SELECT access_mode,CASE WHEN EXISTS(SELECT 1 FROM preview_handovers h WHERE h.preview_id=preview_leases.id) THEN 'permanent' ELSE terminal_state END,owner_machine_id FROM preview_leases WHERE id=$1 AND account_id=$2
AND preview_management_allowed($3,id) AND (NOT $4 OR workspace_preview_management_allowed($3,$5,id)) FOR UPDATE`,
			input.PreviewID, input.AccountID, input.ManagementAccountID, selected, nullableText(ws.TeamID)).Scan(&previous, &state, &machine)
		if err != nil {
			return translate(err)
		}
		if state != "active" {
			return ErrPreviewLeaseTerminal
		}
		q := tx.Queries()
		if previous != input.AccessMode && input.AccessMode != "private" {
			// Under the locks: a mode somebody else set meanwhile, or a machine that changed hands, counts.
			if input.ManagementAccountID != input.AccountID {
				return ErrPreviewAccessOwnerOnly
			}
			if _, err := verifyWorkspacePreviewMachine(ctx, tx, input.AccountID, machine, input.AccessMode, false); err != nil {
				return err
			}
		}
		if previous != input.AccessMode {
			for _, statement := range []string{
				`UPDATE preview_leases SET access_mode=$2 WHERE id=$1`,
				`UPDATE endpoints SET access_mode=$2,updated_at=now() WHERE preview_lease_id=$1`,
			} {
				if _, err := tx.Exec(ctx, statement, input.PreviewID, input.AccessMode); err != nil {
					return translate(err)
				}
			}
			for _, statement := range []string{
				`UPDATE browser_access_sessions SET revoked_at=$2 WHERE resource_kind='preview' AND resource_id=$1 AND revoked_at IS NULL`,
				`UPDATE browser_machine_credentials SET revoked_at=$2 WHERE resource_kind='preview' AND resource_id=$1 AND revoked_at IS NULL`,
			} {
				if _, err := tx.Exec(ctx, statement, input.PreviewID, now); err != nil {
					return translate(err)
				}
			}
			if err := insertPreviewLeaseAudit(ctx, q, previewLeaseAuditInput{
				ID: input.AuditEventID, AccountID: input.AccountID, ActorID: input.ActorID, ActorType: input.ActorType,
				EventType: "preview.access_changed", ChangeType: "update", Outcome: "changed", ResourceID: input.PreviewID,
				IdempotencyKey: "preview.access:" + input.AuditEventID, RequestID: input.RequestID, CorrelationID: input.CorrelationID,
				SourceMachineID: input.SourceMachineID, Metadata: map[string]any{"from": previous, "access_mode": input.AccessMode}, CreatedAt: now,
			}); err != nil {
				return err
			}
		}
		row, err := q.GetPreviewLeaseV1(ctx, dbsqlc.GetPreviewLeaseV1Params{ID: input.PreviewID, AccountID: input.AccountID})
		if err != nil {
			return translate(err)
		}
		lease = previewLeaseRecordFromRow(row)
		return nil
	})
	if err != nil {
		return PreviewLeaseRecord{}, err
	}
	records := []PreviewLeaseRecord{lease}
	err = s.decoratePreviewEndpoints(ctx, records)
	return records[0], err
}
