package environment

import (
	"context"
	"crypto/rand"
	"errors"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"
)

// RebuildVaultRecordsTx is called inside the already-authorized scope/vault
// rotation transaction, after writing its new anchor. The caller must validate
// total-loss authority using the existing owner/reset gate. The previous exact
// live document inventory fences preserving rotations against concurrent edits.
// No operation may use this helper as an ordinary record-write shortcut.
func (s *Service) RebuildVaultRecordsTx(ctx context.Context, tx *db.Tx, c VaultLayerCoordinate, expectedSequence uint64, oldDocumentIDs []string, epoch uint64, writer PasswordVaultMetadata, envelopes []string, totalLoss bool) error {
	if !validLayerCoordinate(c) || !validCounter(epoch) {
		return ErrProtocolInvalid
	}
	if len(envelopes) > vaultprotocol.MaximumScopeRecords || len(oldDocumentIDs) > vaultprotocol.MaximumScopeRecords {
		return ErrLimitExceeded
	}
	anchor, err := readVaultScopeWorkspaceTx(ctx, tx, c.WorkspaceID, c.OwnerKind, c.OwnerID, c.MachineID)
	if err != nil {
		return err
	}
	if anchor.KeyEpoch != epoch {
		return ErrVersionConflict
	}
	var oldEpoch, oldSequence uint64
	err = tx.QueryRow(ctx, `SELECT key_epoch,sequence FROM environment_vault_record_heads WHERE workspace_id=$1 AND owner_kind=$2 AND owner_id=$3 AND machine_id=$4 FOR UPDATE`, c.WorkspaceID, c.OwnerKind, c.OwnerID, c.MachineID).Scan(&oldEpoch, &oldSequence)
	exists := err == nil
	if err != nil && !errors.Is(err, pgx.ErrNoRows) {
		return err
	}
	if oldSequence != expectedSequence || exists && (epoch < oldEpoch || epoch == oldEpoch && oldSequence > 0) {
		return ErrVersionConflict
	}
	if !totalLoss && len(envelopes) != len(oldDocumentIDs) {
		return ErrProtocolInvalid
	}
	if totalLoss && (len(envelopes) != 0 || len(oldDocumentIDs) != 0) {
		return ErrProtocolInvalid
	}
	if !totalLoss && exists {
		expected := map[string]bool{}
		for _, id := range oldDocumentIDs {
			if expected[id] {
				return ErrProtocolInvalid
			}
			expected[id] = true
		}
		rows, err := tx.Query(ctx, `SELECT document_id FROM(SELECT DISTINCT ON(record_id) document_id,deleted FROM environment_vault_record_versions WHERE `+recordScopePredicate+` ORDER BY record_id,revision DESC) current WHERE NOT deleted`, recordArgs(c, oldEpoch)...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				rows.Close()
				return err
			}
			if !expected[id] {
				rows.Close()
				return ErrVersionConflict
			}
			delete(expected, id)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}
		if len(expected) != 0 {
			return ErrVersionConflict
		}
	} else if !totalLoss && len(oldDocumentIDs) > 0 {
		return ErrVersionConflict
	}
	parsed := make([]parsedVaultRecord, 0, len(envelopes))
	seen := map[string]bool{}
	liveBytes := 0
	for _, encoded := range envelopes {
		raw, err := DecodeCanonicalBase64URL(encoded, MaximumVaultRecordBytes)
		if err != nil {
			return err
		}
		record, err := parseVaultRecord(raw, s.passwordVaultIssuer, writer)
		if err != nil {
			return err
		}
		claims := record.Claims
		if (VaultLayerCoordinate{WorkspaceID: claims.WorkspaceID, OwnerKind: claims.OwnerKind, OwnerID: claims.OwnerID, MachineID: claims.MachineID}) != c || claims.KeyEpoch != epoch || claims.Revision != 1 || claims.Deleted || seen[claims.RecordID] {
			return ErrProtocolInvalid
		}
		seen[claims.RecordID] = true
		liveBytes += record.CiphertextBytes
		if liveBytes > vaultprotocol.MaximumScopeBytes {
			return ErrLimitExceeded
		}
		parsed = append(parsed, record)
	}
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return err
	}
	// Delete/recreate the head cascades every old epoch version and cursor key,
	// together with replacing the anchor in the caller's atomic transaction.
	if _, err := tx.Exec(ctx, `DELETE FROM environment_vault_record_heads WHERE workspace_id=$1 AND owner_kind=$2 AND owner_id=$3 AND machine_id=$4`, c.WorkspaceID, c.OwnerKind, c.OwnerID, c.MachineID); err != nil {
		return err
	}
	if _, err := tx.Exec(ctx, `INSERT INTO environment_vault_record_heads(workspace_id,owner_kind,owner_id,machine_id,key_epoch,sequence,cursor_key) VALUES($1,$2,$3,$4,$5,1,$6)`, c.WorkspaceID, c.OwnerKind, c.OwnerID, c.MachineID, epoch, key); err != nil {
		return err
	}
	return insertVaultRecordsTx(ctx, tx, c, epoch, 1, writer.WriterPublicKey[:], parsed)
}
