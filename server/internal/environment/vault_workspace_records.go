package environment

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
)

// VaultWorkspaceRecords is one page of the live encrypted records an account may read in a workspace: the team's,
// its own for all its machines, and its own for single machines. Every record names its place.
type VaultWorkspaceRecords struct {
	Records    []VaultRecordState `json:"records"`
	NextCursor string             `json:"next_cursor,omitempty"`
}

// vaultWorkspaceCursor is the last record sent. It grants nothing: every page checks the account again.
type vaultWorkspaceCursor struct{ Kind, Machine, Record string }

// ListVaultWorkspaceRecords answers what an account can read across a workspace in one query, so a list of variables
// needs no request per place. A team whose variables the account may not read adds none; that is not an error.
func (s *Service) ListVaultWorkspaceRecords(ctx context.Context, account, workspace, cursor string) (VaultWorkspaceRecords, error) {
	out := VaultWorkspaceRecords{Records: []VaultRecordState{}}
	var after vaultWorkspaceCursor
	if cursor != "" {
		raw, err := base64.RawURLEncoding.DecodeString(cursor)
		if err != nil || json.Unmarshal(raw, &after) != nil {
			return out, ErrProtocolInvalid
		}
	}
	err := s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		out = VaultWorkspaceRecords{Records: []VaultRecordState{}}
		if err := lockVaultWorkspace(ctx, tx, false, workspace, account); err != nil {
			return err
		}
		personal, err := authorizeVaultScopeWorkspaceTx(ctx, tx, account, workspace, "personal", account, "")
		if err != nil {
			return err
		}
		var team uint64
		if workspace != "personal" {
			team, err = authorizeVaultScopeWorkspaceTx(ctx, tx, account, workspace, "team", workspace, "")
			if err != nil && !errors.Is(err, ErrNotFound) && !errors.Is(err, ErrKeyAuthorizationRequired) && !errors.Is(err, ErrTeamEntitlementRequired) {
				return err
			}
			if err != nil {
				team = 0
			}
		}
		rows, err := tx.Query(ctx, `SELECT scope.owner_kind,scope.owner_id,scope.machine_id,scope.key_epoch,r.record_id,r.revision,r.sequence,r.document_id,r.envelope,r.writer_public
FROM environment_vault_scopes scope JOIN LATERAL (
 SELECT DISTINCT ON(record_id) record_id,revision,deleted,sequence,document_id,envelope,writer_public FROM environment_vault_record_versions v
 WHERE v.workspace_id=scope.workspace_id AND v.owner_kind=scope.owner_kind AND v.owner_id=scope.owner_id AND v.machine_id=scope.machine_id AND v.key_epoch=scope.key_epoch
 ORDER BY record_id,revision DESC) r ON NOT r.deleted
WHERE scope.workspace_id=$1 AND (
 scope.owner_kind='personal' AND scope.owner_id=$2 AND scope.key_epoch=$3 AND (scope.machine_id='' OR EXISTS(SELECT 1 FROM user_machines m WHERE m.id=scope.machine_id AND m.user_id=$2 AND m.deleted_at IS NULL))
 OR scope.owner_kind='team' AND scope.owner_id=$1 AND scope.machine_id='' AND scope.key_epoch=$4)
AND (scope.owner_kind,scope.machine_id,r.record_id)>($5,$6,$7)
ORDER BY scope.owner_kind,scope.machine_id,r.record_id LIMIT $8`, workspace, account, personal, team, after.Kind, after.Machine, after.Record, connectorprotocol.MaximumVaultRecordsPageSize+1)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			state := VaultRecordState{VaultLayerCoordinate: VaultLayerCoordinate{WorkspaceID: workspace}}
			var raw, writer []byte
			if err := rows.Scan(&state.OwnerKind, &state.OwnerID, &state.MachineID, &state.KeyEpoch, &state.RecordID, &state.Revision, &state.Sequence, &state.DocumentID, &raw, &writer); err != nil {
				return err
			}
			state.Envelope = base64.RawURLEncoding.EncodeToString(raw)
			state.WriterPublic = base64.RawURLEncoding.EncodeToString(writer)
			out.Records = append(out.Records, state)
		}
		if err := rows.Err(); err != nil {
			return err
		}
		if len(out.Records) > connectorprotocol.MaximumVaultRecordsPageSize {
			out.Records = out.Records[:connectorprotocol.MaximumVaultRecordsPageSize]
			last := out.Records[len(out.Records)-1]
			raw, _ := json.Marshal(vaultWorkspaceCursor{last.OwnerKind, last.MachineID, last.RecordID})
			out.NextCursor = base64.RawURLEncoding.EncodeToString(raw)
		}
		return nil
	})
	return out, err
}
