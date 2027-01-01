package environment

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"time"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/connectorprotocol"
	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"
)

const vaultRecordCursorLifetime = 10 * time.Minute
const recordScopePredicate = `workspace_id=$1 AND owner_kind=$2 AND owner_id=$3 AND machine_id=$4 AND key_epoch=$5`

func recordArgs(c VaultLayerCoordinate, epoch uint64) []any {
	return []any{c.WorkspaceID, c.OwnerKind, c.OwnerID, c.MachineID, epoch}
}

type vaultRecordHead struct {
	Epoch, Sequence, Floor uint64
	CursorKey              []byte
}

// Epoch replacement must commit staged records with the scope rotation. Reads
// never silently discard old ciphertext when a rotation has not completed.
func ensureVaultRecordHeadTx(ctx context.Context, tx *db.Tx, c VaultLayerCoordinate, epoch uint64) (vaultRecordHead, error) {
	key := make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return vaultRecordHead{}, err
	}
	_, err := tx.Exec(ctx, `INSERT INTO environment_vault_record_heads(workspace_id,owner_kind,owner_id,machine_id,key_epoch,cursor_key) VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`, c.WorkspaceID, c.OwnerKind, c.OwnerID, c.MachineID, epoch, key)
	if err != nil {
		return vaultRecordHead{}, err
	}
	var h vaultRecordHead
	err = tx.QueryRow(ctx, `SELECT key_epoch,sequence,floor_sequence,cursor_key FROM environment_vault_record_heads WHERE workspace_id=$1 AND owner_kind=$2 AND owner_id=$3 AND machine_id=$4 FOR UPDATE`, c.WorkspaceID, c.OwnerKind, c.OwnerID, c.MachineID).Scan(&h.Epoch, &h.Sequence, &h.Floor, &h.CursorKey)
	if err == nil && h.Epoch != epoch {
		return h, ErrVaultRotationRequired
	}
	return h, err
}
func authorizeVaultRecordsTx(ctx context.Context, tx *db.Tx, account string, c VaultLayerCoordinate, write bool) (uint64, error) {
	epoch, err := authorizeVaultScopeWorkspaceTx(ctx, tx, account, c.WorkspaceID, c.OwnerKind, c.OwnerID, c.MachineID)
	if err != nil {
		return 0, err
	}
	if write {
		allowed, err := vaultLayerWriterTx(ctx, tx, account, c)
		if err != nil {
			return 0, err
		}
		if !allowed {
			return 0, ErrKeyAuthorizationRequired
		}
	}
	scope, err := readVaultScopeWorkspaceTx(ctx, tx, c.WorkspaceID, c.OwnerKind, c.OwnerID, c.MachineID)
	if err != nil {
		return 0, err
	}
	if scope.KeyEpoch != epoch {
		return 0, ErrVaultRotationRequired
	}
	return epoch, nil
}
func (s *Service) PutVaultRecords(ctx context.Context, account string, c VaultLayerCoordinate, in VaultRecordsPut) (VaultRecordsWritten, error) {
	var out VaultRecordsWritten
	if !validLayerCoordinate(c) || len(in.Records) == 0 {
		return out, ErrProtocolInvalid
	}
	if len(in.Records) > vaultprotocol.MaximumScopeRecords {
		return out, ErrLimitExceeded
	}
	err := s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := lockVaultWorkspace(ctx, tx, true, c.WorkspaceID, account); err != nil {
			return err
		}
		epoch, err := authorizeVaultRecordsTx(ctx, tx, account, c, true)
		if err != nil {
			return err
		}
		replay, digest, err := vaultOperationTx(ctx, tx, account, in.OperationID, "records:"+c.WorkspaceID+":"+c.OwnerKind+":"+c.OwnerID+":"+c.MachineID, in, &out)
		if err != nil || replay {
			return err
		}
		writer, err := s.vaultMetadataTx(ctx, tx, account)
		if err != nil {
			return err
		}
		head, err := ensureVaultRecordHeadTx(ctx, tx, c, epoch)
		if err != nil {
			return err
		}
		if head.Sequence >= MaxBrowserInteger {
			return ErrLimitExceeded
		}
		sequence := head.Sequence + 1
		seen := map[string]bool{}
		total := 0
		parsed := make([]parsedVaultRecord, 0, len(in.Records))
		ids := make([]string, 0, len(in.Records))
		for _, mutation := range in.Records {
			raw, err := DecodeCanonicalBase64URL(mutation.Envelope, MaximumVaultRecordBytes)
			if err != nil {
				return err
			}
			r, err := parseVaultRecord(raw, s.passwordVaultIssuer, writer)
			if err != nil {
				return err
			}
			total += r.CiphertextBytes
			if total > vaultprotocol.MaximumScopeBytes {
				return ErrLimitExceeded
			}
			if (VaultLayerCoordinate{WorkspaceID: r.Claims.WorkspaceID, OwnerKind: r.Claims.OwnerKind, OwnerID: r.Claims.OwnerID, MachineID: r.Claims.MachineID}) != c || r.Claims.KeyEpoch != epoch {
				return ErrKeyAuthorizationRequired
			}
			if seen[r.Claims.RecordID] || mutation.ExpectedRevision >= MaxBrowserInteger || r.Claims.Revision != mutation.ExpectedRevision+1 {
				return ErrProtocolInvalid
			}
			seen[r.Claims.RecordID] = true
			parsed = append(parsed, r)
			ids = append(ids, r.Claims.RecordID)
		}
		// One read of every record's current revision and one insert for the batch, not two round trips per
		// record: the batch holds the vault lock for that long.
		current := make(map[string]uint64, len(ids))
		rows, err := tx.Query(ctx, `SELECT DISTINCT ON(record_id) record_id,revision FROM environment_vault_record_versions WHERE `+recordScopePredicate+` AND record_id=ANY($6::text[]) ORDER BY record_id,revision DESC`, append(recordArgs(c, epoch), ids)...)
		if err != nil {
			return err
		}
		for rows.Next() {
			var id string
			var revision uint64
			if err := rows.Scan(&id, &revision); err != nil {
				rows.Close()
				return err
			}
			current[id] = revision
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
		for i, r := range parsed {
			if current[r.Claims.RecordID] != in.Records[i].ExpectedRevision {
				return ErrVersionConflict
			}
		}
		if err := insertVaultRecordsTx(ctx, tx, c, epoch, sequence, writer.WriterPublicKey[:], parsed); err != nil {
			return err
		}
		var held, bytes int
		// The stored binary values expand to unpadded base64url on both read paths.
		err = tx.QueryRow(ctx, `SELECT
 COALESCE(sum((4::bigint * octet_length(envelope) + 2) / 3
   + (4 * octet_length(writer_public) + 2) / 3 + octet_length(document_id) + $6::bigint),0),
 COALESCE(sum(ciphertext_bytes) FILTER (WHERE NOT deleted),0)
 FROM (
 SELECT DISTINCT ON (record_id) deleted, ciphertext_bytes, envelope, writer_public, document_id
 FROM environment_vault_record_versions WHERE `+recordScopePredicate+` ORDER BY record_id, revision DESC
 ) current`, append(recordArgs(c, epoch), connectorprotocol.VaultRecordSnapshotOverhead)...).Scan(&held, &bytes)
		if err != nil {
			return err
		}
		if held > connectorprotocol.MaximumSnapshotBytes || bytes > vaultprotocol.MaximumScopeBytes {
			return ErrLimitExceeded
		}
		_, err = tx.Exec(ctx, `UPDATE environment_vault_record_heads SET sequence=$5 WHERE workspace_id=$1 AND owner_kind=$2 AND owner_id=$3 AND machine_id=$4`, c.WorkspaceID, c.OwnerKind, c.OwnerID, c.MachineID, sequence)
		if err != nil {
			return err
		}
		out.Sequence = sequence
		out.AfterSequence = head.Sequence
		if err := recordVariablesTx(ctx, tx, account, c, in.OperationID, len(parsed)); err != nil {
			return err
		}
		if err := pruneVaultRecordHistoryTx(ctx, tx, c, epoch, s.now().Add(-vaultRecordCursorLifetime)); err != nil {
			return err
		}
		return saveVaultOperationTx(ctx, tx, account, in.OperationID, digest, out)
	})
	return out, err
}

// recordVariablesTx writes that variables of a scope were set or deleted. Names and values are sealed: only how many.
func recordVariablesTx(ctx context.Context, tx *db.Tx, account string, c VaultLayerCoordinate, operation string, count int) error {
	metadata := map[string]any{"count": count}
	if c.MachineID != "" {
		metadata["machine_id"] = c.MachineID
	}
	if c.OwnerKind == "team" {
		return teams.AuditTx(ctx, tx, account, c.OwnerID, "environment.changed", "records:"+operation, metadata)
	}
	return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: account, ActorType: audit.ActorUser, EventType: "environment.changed",
		ResourceType: "user", ResourceID: account, IdempotencyKey: account + ":records:" + operation, Metadata: metadata})
}

// insertVaultRecordsTx stores one revision of each record with one statement.
func insertVaultRecordsTx(ctx context.Context, tx *db.Tx, c VaultLayerCoordinate, epoch, sequence uint64, writer []byte, records []parsedVaultRecord) error {
	var ids, documents []string
	var revisions []uint64
	var deleted []bool
	var envelopes [][]byte
	var ciphertext []int
	for _, r := range records {
		ids, revisions, deleted = append(ids, r.Claims.RecordID), append(revisions, r.Claims.Revision), append(deleted, r.Claims.Deleted)
		documents, envelopes, ciphertext = append(documents, DocumentID(r.Raw)), append(envelopes, r.Raw), append(ciphertext, r.CiphertextBytes)
	}
	_, err := tx.Exec(ctx, `INSERT INTO environment_vault_record_versions(workspace_id,owner_kind,owner_id,machine_id,key_epoch,record_id,revision,deleted,sequence,document_id,envelope,ciphertext_bytes,writer_public)
 SELECT $1,$2,$3,$4,$5,v.record_id,v.revision,v.deleted,$7,v.document_id,v.envelope,v.ciphertext_bytes,$8
 FROM unnest($6::text[],$9::bigint[],$10::boolean[],$11::text[],$12::bytea[],$13::integer[]) AS v(record_id,revision,deleted,document_id,envelope,ciphertext_bytes)`,
		append(recordArgs(c, epoch), ids, sequence, writer, revisions, deleted, documents, envelopes, ciphertext)...)
	return err
}
func pruneVaultRecordHistoryTx(ctx context.Context, tx *db.Tx, c VaultLayerCoordinate, epoch uint64, cutoff time.Time) error {
	// A version is needed only for snapshots before the sequence that supersedes it.
	// Retain newest history first and expire snapshots older than the new floor.
	_, err := tx.Exec(ctx, `WITH versions AS MATERIALIZED (
 SELECT ctid, sequence, created_at, octet_length(envelope) AS bytes,
        lead(sequence) OVER (PARTITION BY record_id ORDER BY revision) AS superseded_at
 FROM environment_vault_record_versions WHERE `+recordScopePredicate+`
), history AS (
 SELECT superseded_at, sum(sum(bytes)) OVER (ORDER BY superseded_at DESC) AS retained_bytes
 FROM versions WHERE superseded_at IS NOT NULL GROUP BY superseded_at
), floor AS (
 SELECT GREATEST(
  (SELECT COALESCE(max(sequence),0) FROM versions WHERE created_at<$6),
  (SELECT COALESCE(max(superseded_at),0) FROM history WHERE retained_bytes>$7::bigint)
 ) AS sequence
), pruned AS (
 DELETE FROM environment_vault_record_versions
 WHERE ctid = ANY(ARRAY(
  SELECT versions.ctid FROM versions, floor WHERE versions.superseded_at<=floor.sequence
 ))
)
UPDATE environment_vault_record_heads head SET floor_sequence=floor.sequence FROM floor
WHERE head.workspace_id=$1 AND head.owner_kind=$2 AND head.owner_id=$3 AND head.machine_id=$4
 AND head.key_epoch=$5 AND head.floor_sequence<floor.sequence`, append(recordArgs(c, epoch), cutoff, MaximumVaultRecordHistoryBytes)...)
	return err
}

type vaultRecordCursor struct {
	Coordinate            VaultLayerCoordinate
	Account               string
	Epoch, After, Through uint64
	Last                  string
	Expires               int64
}

func encodeRecordCursor(c vaultRecordCursor, key []byte) string {
	b, _ := json.Marshal(c)
	m := hmac.New(sha256.New, key)
	m.Write(b)
	return base64.RawURLEncoding.EncodeToString(append(b, m.Sum(nil)...))
}
func decodeRecordCursor(token string, key []byte) (vaultRecordCursor, error) {
	var c vaultRecordCursor
	b, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil || len(b) <= 32 || len(b) > 2048 {
		return c, ErrProtocolInvalid
	}
	raw, sig := b[:len(b)-32], b[len(b)-32:]
	m := hmac.New(sha256.New, key)
	m.Write(raw)
	if !hmac.Equal(sig, m.Sum(nil)) || json.Unmarshal(raw, &c) != nil {
		return c, ErrProtocolInvalid
	}
	return c, nil
}
func readVaultRecordsPageTx(ctx context.Context, tx *db.Tx, account string, c VaultLayerCoordinate, epoch uint64, q VaultRecordsQuery, now time.Time) (VaultRecordsPage, error) {
	out := VaultRecordsPage{Records: []VaultRecordState{}, AfterSequence: q.AfterSequence}
	if q.Limit < 1 || q.Limit > connectorprotocol.MaximumVaultRecordsPageSize || q.AfterSequence > MaxBrowserInteger {
		return out, ErrProtocolInvalid
	}
	head, err := ensureVaultRecordHeadTx(ctx, tx, c, epoch)
	if err != nil {
		return out, err
	}
	through := head.Sequence
	if q.ThroughSequence != nil {
		through = *q.ThroughSequence
	}
	last := ""
	expires := now.Add(vaultRecordCursorLifetime).Unix()
	if q.Cursor != "" {
		cur, err := decodeRecordCursor(q.Cursor, head.CursorKey)
		if err != nil {
			return out, err
		}
		if cur.Coordinate != c || cur.Account != account || cur.Epoch != epoch || cur.After != q.AfterSequence || (q.ThroughSequence != nil && cur.Through != *q.ThroughSequence) {
			return out, ErrKeyAuthorizationRequired
		}
		if cur.Expires <= now.Unix() {
			return out, ErrVaultRecordCursorExpired
		}
		through, last, expires = cur.Through, cur.Last, cur.Expires
	}
	if through > head.Sequence || q.AfterSequence > through {
		return out, ErrProtocolInvalid
	}
	if through < head.Floor || (q.AfterSequence > 0 && q.AfterSequence < head.Floor) {
		return out, ErrVaultRecordCursorExpired
	}
	out.Sequence = through
	args := append(recordArgs(c, epoch), through, q.AfterSequence, last, q.Limit+1)
	rows, err := tx.Query(ctx, `SELECT record_id,revision,deleted,sequence,document_id,envelope,writer_public FROM(SELECT DISTINCT ON(record_id) record_id,revision,deleted,sequence,document_id,envelope,writer_public FROM environment_vault_record_versions WHERE `+recordScopePredicate+` AND sequence<=$6 ORDER BY record_id,revision DESC) snapshot WHERE ($7=0 OR sequence>$7) AND record_id>$8 ORDER BY record_id LIMIT $9`, args...)
	if err != nil {
		return out, err
	}
	defer rows.Close()
	for rows.Next() {
		state := VaultRecordState{VaultLayerCoordinate: c, KeyEpoch: epoch}
		var raw, writer []byte
		if err := rows.Scan(&state.RecordID, &state.Revision, &state.Deleted, &state.Sequence, &state.DocumentID, &raw, &writer); err != nil {
			return out, err
		}
		state.Envelope = base64.RawURLEncoding.EncodeToString(raw)
		state.WriterPublic = base64.RawURLEncoding.EncodeToString(writer)
		out.Records = append(out.Records, state)
	}
	if err := rows.Err(); err != nil {
		return out, err
	}
	if len(out.Records) > q.Limit {
		out.Records = out.Records[:q.Limit]
		out.NextCursor = encodeRecordCursor(vaultRecordCursor{Coordinate: c, Account: account, Epoch: epoch, After: q.AfterSequence, Through: through, Last: out.Records[len(out.Records)-1].RecordID, Expires: expires}, head.CursorKey)
	}
	return out, nil
}
func (s *Service) ListVaultRecords(ctx context.Context, account string, c VaultLayerCoordinate, q VaultRecordsQuery) (VaultRecordsPage, error) {
	var out VaultRecordsPage
	err := s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := lockVaultWorkspace(ctx, tx, false, c.WorkspaceID, personalOwner(c.OwnerKind, c.OwnerID)...); err != nil {
			return err
		}
		epoch, err := authorizeVaultRecordsTx(ctx, tx, account, c, false)
		if err != nil {
			return err
		}
		out, err = readVaultRecordsPageTx(ctx, tx, account, c, epoch, q, s.now())
		return err
	})
	return out, err
}
func (s *Service) GetVaultRecord(ctx context.Context, account string, c VaultLayerCoordinate, id string) (VaultRecordState, error) {
	var out VaultRecordState
	if !validVaultRecordID(id) {
		return out, ErrProtocolInvalid
	}
	err := s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := lockVaultWorkspace(ctx, tx, false, c.WorkspaceID, personalOwner(c.OwnerKind, c.OwnerID)...); err != nil {
			return err
		}
		epoch, err := authorizeVaultRecordsTx(ctx, tx, account, c, false)
		if err != nil {
			return err
		}
		out = VaultRecordState{VaultLayerCoordinate: c, KeyEpoch: epoch}
		var raw, writer []byte
		err = tx.QueryRow(ctx, `SELECT record_id,revision,deleted,sequence,document_id,envelope,writer_public FROM environment_vault_record_versions WHERE `+recordScopePredicate+` AND record_id=$6 ORDER BY revision DESC LIMIT 1`, append(recordArgs(c, epoch), id)...).Scan(&out.RecordID, &out.Revision, &out.Deleted, &out.Sequence, &out.DocumentID, &raw, &writer)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		out.Envelope = base64.RawURLEncoding.EncodeToString(raw)
		out.WriterPublic = base64.RawURLEncoding.EncodeToString(writer)
		return err
	})
	return out, err
}

// ListVaultHostRecords selects records from the same fresh authorized launch context;
// callers cannot name another member's private coordinate.
func (s *Service) ListVaultHostRecords(ctx context.Context, machineOwner, machine, actor, workspace string, c VaultLayerCoordinate, q VaultRecordsQuery) (VaultRecordsPage, error) {
	var out VaultRecordsPage
	launch, err := s.layerContext(ctx, machineOwner, machine, actor, workspace)
	if err != nil {
		return out, err
	}
	// A personal machine reads a team's records only for a launch in that team, as VaultHostLayerContext admits it.
	if workspace != "personal" && !launch.Recipient.TeamOwned {
		if err := s.requireLaunchGrant(ctx, machine, actor, workspace); err != nil {
			return out, err
		}
	}
	var layer *VaultLayerDelivery
	for i := range launch.Layers {
		if launch.Layers[i].Source.VaultLayerCoordinate == c {
			layer = &launch.Layers[i]
			break
		}
	}
	if layer == nil {
		return out, ErrKeyAuthorizationRequired
	}
	if layer.State != "ready" {
		return out, ErrVaultRotationRequired
	}
	// Reauthorize and read under one scope lock so revocation between context and
	// record read cannot disclose another actor's private source.
	err = s.db.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := lockVaultWorkspace(ctx, tx, false, workspace, machineOwner, actor); err != nil {
			return err
		}
		if _, err := authorizeVaultHostTx(ctx, tx, machineOwner, machine); err != nil {
			return err
		}
		if workspace != "personal" {
			if err := requireVaultWorkspaceMemberTx(ctx, tx, actor, workspace); err != nil {
				return err
			}
			if err := requireVaultTeamMachineTx(ctx, tx, machineOwner, machine, workspace); err != nil {
				return err
			}
		} else if err := requireVaultWorkspaceOnMachineTx(ctx, tx, machineOwner, machine, workspace); err != nil {
			return err
		}
		current, err := readVaultLayerTx(ctx, tx, machine, c)
		if err != nil {
			return err
		}
		if current.State != "ready" || current.Source.KeyEpoch != layer.Source.KeyEpoch {
			return ErrVaultRotationRequired
		}
		out, err = readVaultRecordsPageTx(ctx, tx, actor, c, current.Source.KeyEpoch, q, s.now())
		return err
	})
	return out, err
}
