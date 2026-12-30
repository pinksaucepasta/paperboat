package teaminbox

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/teambucket"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/recording"
	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
	bucket "github.com/pinksaucepasta/paperboat/shared/teambucket"
)

type Buckets interface {
	StoreFor(context.Context, *db.Tx, string) (teambucket.ObjectStore, error)
}

func (s *Service) SetBuckets(b Buckets) { s.buckets = b }

func (s *Service) storedBucket(ctx context.Context, tx *db.Tx, team string) (teambucket.ObjectStore, error) {
	if s.buckets == nil {
		return nil, ErrOffline
	}
	store, err := s.buckets.StoreFor(ctx, tx, team)
	if errors.Is(err, teambucket.ErrNotFound) {
		return nil, ErrOffline
	}
	return store, err
}

// storedRecipientsTx are the machines that can open what waits for destination: a team's machine only itself, else any
// personal machine of account, which chooses one when it accepts.
func storedRecipientsTx(ctx context.Context, tx *db.Tx, account, destination string) ([]wire.Recipient, error) {
	rows, err := tx.Query(ctx, `SELECT h.machine_id,h.host_public FROM environment_vault_hosts h
 JOIN user_machines m ON m.id=h.machine_id AND m.user_id=h.account_id
 JOIN user_machines d ON d.id=$2
 WHERE h.machine_id IN (SELECT own.id FROM user_machines own WHERE own.user_id=$1 AND own.owner_team_id IS NULL UNION SELECT $2::text)
 AND (d.owner_team_id IS NULL OR m.id=d.id) AND m.deleted_at IS NULL AND m.revoked_at IS NULL
 AND m.installation_generation=h.installation_generation
 AND m.configured_capabilities @> ARRAY['file_receive'] ORDER BY h.machine_id LIMIT $3`, account, destination, wire.MaxRecipients+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []wire.Recipient{}
	for rows.Next() {
		var r wire.Recipient
		if err := rows.Scan(&r.MachineID, &r.HostPublic); err != nil {
			return nil, err
		}
		out = append(out, r)
	}
	if len(out) == 0 {
		return nil, ErrOffline
	}
	if len(out) > wire.MaxRecipients {
		return nil, ErrLimit
	}
	return out, rows.Err()
}

// hasKeyTx is ErrNoKey unless machine can open what waits for it.
func hasKeyTx(ctx context.Context, tx *db.Tx, account, machine string) error {
	recipients, err := storedRecipientsTx(ctx, tx, account, machine)
	if err != nil && !errors.Is(err, ErrOffline) {
		return err
	}
	if !slices.ContainsFunc(recipients, func(r wire.Recipient) bool { return r.MachineID == machine }) {
		return ErrNoKey
	}
	return nil
}

// inStoredTeamTx runs fn ordered against the writes of the request's team only, never other teams' (FIX-TEAMLOCK).
// A request's team never changes, so it is read before the transaction and its fence lock is the first statement.
// Shared mode: these transactions write only their own request row, so they do not wait for each other.
func (s *Service) inStoredTeamTx(ctx context.Context, id string, fn func(context.Context, *db.Tx) error) error {
	var team string
	err := s.db.SQL().QueryRowContext(ctx, `SELECT team_id FROM paperboat.team_inbox_requests WHERE request_id=$1`, id).Scan(&team)
	if noRows(err) {
		return ErrNotFound
	}
	if err != nil {
		return err
	}
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := db.LockTeamReadsFor(ctx, tx, team); err != nil {
			return err
		}
		return fn(ctx, tx)
	})
}

func (s *Service) StoredRecipients(ctx context.Context, sender, id string) ([]wire.Recipient, error) {
	var out []wire.Recipient
	err := s.db.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		out = nil // a replay starts over (InReadOnlySnapshot)
		r, err := readTx(ctx, tx, id, sender)
		if err != nil {
			return err
		}
		if !r.Stored {
			return ErrNotFound
		}
		if err := partyTx(ctx, tx, r, sender, ssoCheckTx); err != nil {
			return err
		}
		if r.RecipientAccount == sender && r.SenderAccount != sender {
			m, _, err := readStoredTx(ctx, tx, id)
			if err != nil {
				return err
			}
			for machine := range m.SealedKeys {
				out = append(out, wire.Recipient{MachineID: machine})
			}
			sort.Slice(out, func(i, j int) bool { return out[i].MachineID < out[j].MachineID })
			return nil
		}
		if r.SenderAccount != sender {
			return ErrNotFound
		}
		out, err = storedRecipientsTx(ctx, tx, r.RecipientAccount, r.DestinationMachineID)
		return err
	})
	return out, err
}

// uploaderTx lets the sender of r put its files in the team's bucket while they may still send them: what creating the
// send asked for (routeTx).
func uploaderTx(ctx context.Context, tx *db.Tx, r Request) error {
	if err := partyTx(ctx, tx, r, r.SenderAccount, teams.SSOGuardTx); err != nil || recording.IsPersonalScope(r.TeamID) {
		return err
	}
	var granted bool
	if err := tx.QueryRow(ctx, `SELECT `+senderGranted+` FROM team_inbox_requests r WHERE r.request_id=$1`, r.RequestID).Scan(&granted); err != nil {
		return err
	}
	if !granted {
		return ErrNotFound
	}
	return nil
}

// PutStored freezes the ciphertext manifest before any upload URL is issued. A
// retry must present exactly the same manifest, including every sealed key.
func (s *Service) PutStored(ctx context.Context, sender, id string, in wire.Metadata) error {
	return s.inStoredTeamTx(ctx, id, func(ctx context.Context, tx *db.Tx) error {
		r, err := readTx(ctx, tx, id, sender)
		if err != nil {
			return err
		}
		if r.SenderAccount != sender || !r.Stored {
			return ErrNotFound
		}
		if err := uploaderTx(ctx, tx, r); err != nil {
			return err
		}
		if !r.ExpiresAt.After(s.now()) || (r.Status != "pending" && r.Status != "approved") {
			return ErrConflict
		}
		recipients, err := storedRecipientsTx(ctx, tx, r.RecipientAccount, r.DestinationMachineID)
		if err != nil {
			return err
		}
		if err = validateStored(r.FileCount, r.TotalBytes, in, recipients); err != nil {
			return err
		}
		if err := sourceWriterTx(ctx, tx, r.SourceMachineID, sender, in.WriterPublic); err != nil {
			return err
		}
		raw, err := json.Marshal(in)
		if err != nil || len(raw) > wire.MaxMetadataBytes {
			return ErrInvalid
		}
		var existing []byte
		if err = tx.QueryRow(ctx, `SELECT stored_metadata FROM team_inbox_requests WHERE request_id=$1 FOR UPDATE`, id).Scan(&existing); err != nil {
			return err
		}
		if len(existing) > 0 {
			var old wire.Metadata
			if json.Unmarshal(existing, &old) != nil || !reflect.DeepEqual(old, in) {
				return ErrConflict
			}
			return nil
		}
		_, err = tx.Exec(ctx, `UPDATE team_inbox_requests SET stored_metadata=$2,updated_at=$3 WHERE request_id=$1`, id, raw, s.now())
		return err
	})
}

// partOverhead is the nonce and tag of a sealed part.
const partOverhead = 12 + 16

// sealedBytes is the most that total bytes in count files take sealed: each file has at most one part that is not full.
func sealedBytes(count int, total int64) int64 {
	return total + partOverhead*(int64(count)+total/(bucket.MaxObjectBytes-partOverhead))
}

// validateStored checks the parts against the row's file count and total: files 0..count-1 in order, each file's
// parts contiguous from offset 0, and the plaintext bytes summing to the total. File sizes are sealed.
func validateStored(count int, total int64, in wire.Metadata, recipients []wire.Recipient) error {
	if count < 1 || len(in.WriterPublic) != 32 || len(in.Parts) < 1 || len(in.Parts) > wire.MaxParts || len(in.SealedKeys) != len(recipients) {
		return ErrInvalid
	}
	for _, r := range recipients {
		if len(in.SealedKeys[r.MachineID]) < hybridkem.Overhead || len(in.SealedKeys[r.MachineID]) > wire.MaxSealedKeyBytes {
			return ErrInvalid
		}
	}
	offsets := make([]int64, count)
	var sum int64
	last := -1
	for i, p := range in.Parts {
		if p.Index != i || p.File < 0 || p.File != last && p.File != last+1 || p.File >= count || p.Offset != offsets[p.File] || p.Bytes < partOverhead || p.Bytes > bucket.MaxObjectBytes {
			return ErrInvalid
		}
		if (bucket.Segment{Index: i, Bytes: p.Bytes, SHA256: p.SHA256}).Validate() != nil {
			return ErrInvalid
		}
		offsets[p.File] += p.Bytes - partOverhead
		sum += p.Bytes - partOverhead
		last = p.File
	}
	if last != count-1 || sum != total {
		return ErrInvalid
	}
	return nil
}

func readStoredTx(ctx context.Context, tx *db.Tx, id string) (wire.Metadata, string, error) {
	var raw []byte
	var prefix string
	err := tx.QueryRow(ctx, `SELECT stored_metadata,stored_prefix FROM team_inbox_requests WHERE request_id=$1 AND stored_prefix IS NOT NULL AND stored_deleted_at IS NULL`, id).Scan(&raw, &prefix)
	if noRows(err) {
		return wire.Metadata{}, "", ErrNotFound
	}
	if err != nil {
		return wire.Metadata{}, "", err
	}
	var m wire.Metadata
	if len(raw) == 0 {
		return m, "", ErrPending
	}
	err = json.Unmarshal(raw, &m)
	return m, prefix, err
}

// StoredUploadURLs binds each PUT to the frozen size and checksum. The expiry
// is retained so cleanup also removes a late PUT made with an outstanding URL.
func (s *Service) StoredUploadURLs(ctx context.Context, sender, id string, in wire.Range) (wire.URLs, error) {
	var out wire.URLs
	err := s.inStoredTeamTx(ctx, id, func(ctx context.Context, tx *db.Tx) error {
		r, err := readTx(ctx, tx, id, sender)
		if err != nil {
			return err
		}
		if r.SenderAccount != sender || !r.Stored {
			return ErrNotFound
		}
		if err := uploaderTx(ctx, tx, r); err != nil {
			return err
		}
		if r.HeldMachineID != "" || !r.ExpiresAt.After(s.now()) || (r.Status != "pending" && r.Status != "approved") {
			return ErrConflict
		}
		m, prefix, err := readStoredTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if in.First < 0 || in.Count < 1 || in.Count > bucket.MaxSegmentsPerBatch || in.First > len(m.Parts)-in.Count {
			return ErrInvalid
		}
		store, err := s.storedBucket(ctx, tx, r.TeamID)
		if err != nil {
			return err
		}
		if store.Config().Prefix != prefix {
			return ErrConflict
		}
		if in.First > 0 {
			if err := uploadGoesOnTx(ctx, tx, id); err != nil {
				return err
			}
		}
		for _, p := range m.Parts[in.First : in.First+in.Count] {
			key, err := wire.PartKey(prefix, id, p.Index)
			if err != nil {
				return ErrInvalid
			}
			authority, err := store.PresignPut(ctx, key, p.Bytes, p.SHA256, bucket.URLLifetime)
			if err != nil {
				return err
			}
			out.URLs = append(out.URLs, authority)
		}
		_, err = tx.Exec(ctx, `UPDATE team_inbox_requests SET stored_upload_until=$2,stored_restart=false WHERE request_id=$1`, id, s.now().Add(bucket.URLLifetime))
		return err
	})
	return out, err
}

// uploadGoesOnTx is ErrRestart when the server's storage changed since the upload began, so that no send is half in one place and
// half in another.
func uploadGoesOnTx(ctx context.Context, tx *db.Tx, id string) error {
	var restart bool
	err := tx.QueryRow(ctx, `SELECT stored_restart FROM team_inbox_requests WHERE request_id=$1`, id).Scan(&restart)
	if err == nil && restart {
		return ErrRestart
	}
	return err
}

func (s *Service) StoredUploaded(ctx context.Context, sender, id string) error {
	return s.inStoredTeamTx(ctx, id, func(ctx context.Context, tx *db.Tx) error {
		r, err := readTx(ctx, tx, id, sender)
		if err != nil {
			return err
		}
		if err := partyTx(ctx, tx, r, sender, teams.SSOGuardTx); err != nil {
			return err
		}
		if err := uploadGoesOnTx(ctx, tx, id); err != nil {
			return err
		}
		tag, err := tx.Exec(ctx, `UPDATE team_inbox_requests SET stored_uploaded=true,updated_at=$3
 WHERE request_id=$1 AND sender_account=$2 AND stored_metadata IS NOT NULL AND stored_deleted_at IS NULL
 AND expires_at>$3 AND status IN('pending','approved')`, id, sender, s.now())
		if err == nil && tag.RowsAffected() == 0 {
			return ErrConflict
		}
		return err
	})
}

// senderGranted: request r's team still lets its sender, signed in through its SSO, send files to r's machine.
const senderGranted = `team_machine_capability_allowed(r.sender_account,r.team_id,r.destination_machine_id,'files')`

// senderSSODue: its sender, a member, lacks the sign-in. That passes, so it never ends a request.
const senderSSODue = `NOT team_member_sso_ok(r.team_id,r.sender_account)`

// recipientsMachine: machine d is one request r may go to: a personal machine of its recipient, or the machine of r's
// team that its sender has files on.
const recipientsMachine = `(d.owner_team_id IS NULL AND d.user_id=r.recipient_account OR d.owner_team_id=r.team_id AND r.sender_account=r.recipient_account)`

// storedAuthorized is independent of sender reachability. Current membership,
// machine custody and the original file grant remain required after upload.
const storedAuthorized = storedParties + senderGranted + `))`

// storedKept is storedAuthorized, also while the sender's SSO sign-in is due: the files wait for it.
const storedKept = storedParties + `(` + senderGranted + ` OR ` + senderSSODue + `)))`

const storedParties = `(r.team_id='personal:'||r.recipient_account AND r.sender_account=r.recipient_account
 AND EXISTS(SELECT 1 FROM user_machines d WHERE d.id=r.destination_machine_id AND d.user_id=r.recipient_account AND d.owner_team_id IS NULL AND d.deleted_at IS NULL AND d.revoked_at IS NULL)
 AND (EXISTS(SELECT 1 FROM user_machines source WHERE source.id=r.source_machine_id AND source.user_id=r.sender_account AND source.revoked_at IS NULL AND source.deleted_at IS NULL)
  OR EXISTS(SELECT 1 FROM phones p JOIN cli_client_sessions app ON app.id=p.session_id AND app.user_id=p.user_id WHERE p.id=r.source_machine_id AND p.user_id=r.sender_account AND app.device_type='app' AND app.state='active' AND app.revoked_at IS NULL AND app.user_machine_id IS NULL))
 OR EXISTS(SELECT 1 FROM teams t
 JOIN team_members a ON a.team_id=t.team_id AND a.account_id=r.sender_account AND a.active
 JOIN team_members b ON b.team_id=t.team_id AND b.account_id=r.recipient_account AND b.active
 JOIN user_machines source ON source.id=r.source_machine_id AND source.revoked_at IS NULL AND source.deleted_at IS NULL
 JOIN user_machines d ON d.id=r.destination_machine_id AND ` + recipientsMachine + ` AND d.deleted_at IS NULL AND d.revoked_at IS NULL
 WHERE t.team_id=r.team_id AND t.deleted_at IS NULL AND NOT t.suspended AND team_paid_entitled(t.team_id)
 AND `

const storedMachineAllowed = `EXISTS(SELECT 1 FROM user_machines d JOIN environment_vault_hosts h ON h.machine_id=d.id AND h.account_id=d.user_id
 WHERE d.id=$1 AND ` + recipientsMachine + ` AND (d.owner_team_id IS NULL OR d.id=r.destination_machine_id) AND d.deleted_at IS NULL AND d.revoked_at IS NULL
 AND d.installation_generation=h.installation_generation AND d.configured_capabilities @> ARRAY['file_receive'])
 AND coalesce(r.stored_metadata->'sealed_keys' ? $1,false)`

func (s *Service) StoredDeliverable(ctx context.Context, machine string) (wire.Page, error) {
	out := wire.Page{Transfers: []wire.Delivery{}}
	err := s.db.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		out.Transfers = out.Transfers[:0] // a replay starts over (InReadOnlySnapshot)
		rows, err := tx.Query(ctx, `SELECT r.request_id,r.manifest_digest,r.sealed_manifest,coalesce(r.file_count,0),coalesce(r.total_bytes,0),r.stored_metadata,r.source_machine_id,r.sender_account,r.held_machine_id IS NOT NULL FROM team_inbox_requests r
 WHERE r.stored_uploaded AND r.stored_deleted_at IS NULL AND r.expires_at>$2
 AND (r.status='approved' AND r.stored_machine_id=$1 OR r.status='consumed' AND r.stored_machine_id=$1)
 AND `+storedMachineAllowed+` AND `+storedAuthorized+` ORDER BY r.created_at LIMIT 8`, machine, s.now())
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var d wire.Delivery
			var meta []byte
			if err := rows.Scan(&d.RequestID, &d.ManifestDigest, &d.SealedManifest, &d.FileCount, &d.TotalBytes, &meta, &d.SourceMachineID, &d.SenderAccount, &d.Held); err != nil {
				return err
			}
			if err := json.Unmarshal(meta, &d.Metadata); err != nil {
				return err
			}
			d.Metadata.SealedKeys = map[string][]byte{machine: d.Metadata.SealedKeys[machine]}
			out.Transfers = append(out.Transfers, d)
		}
		return rows.Err()
	})
	return out, err
}

func (s *Service) StoredDownloadURLs(ctx context.Context, machine, id string, in wire.Range) (wire.URLs, error) {
	var out wire.URLs
	err := s.inStoredTeamTx(ctx, id, func(ctx context.Context, tx *db.Tx) error {
		// Accepting named one machine; every retry is fenced to it, so two online hosts
		// cannot both publish the transfer.
		var team string
		var held bool
		err := tx.QueryRow(ctx, `UPDATE team_inbox_requests r SET stored_machine_id=$1,status='consumed',consumed_at=coalesce(consumed_at,$3),updated_at=$3
 WHERE r.request_id=$2 AND r.stored_uploaded AND r.stored_deleted_at IS NULL AND r.expires_at>$3
 AND (r.status='approved' AND r.stored_machine_id=$1 OR r.status='consumed' AND r.stored_machine_id=$1)
 AND `+storedMachineAllowed+` AND `+storedAuthorized+` RETURNING r.team_id,r.held_machine_id IS NOT NULL`, machine, id, s.now()).Scan(&team, &held)
		if noRows(err) {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		m, prefix, err := readStoredTx(ctx, tx, id)
		if err != nil {
			return err
		}
		if in.First < 0 || in.Count < 1 || in.Count > bucket.MaxSegmentsPerBatch || in.First > len(m.Parts)-in.Count {
			return ErrInvalid
		}
		if held { // the parts are on the machine already: the call only fences the request to it
			return nil
		}
		store, err := s.storedBucket(ctx, tx, team)
		if err != nil {
			return err
		}
		for _, p := range m.Parts[in.First : in.First+in.Count] {
			key, err := wire.PartKey(prefix, id, p.Index)
			if err != nil {
				return ErrInvalid
			}
			a, err := store.PresignGet(ctx, key, bucket.URLLifetime)
			if err != nil {
				return err
			}
			out.URLs = append(out.URLs, a)
		}
		return nil
	})
	return out, err
}

func (s *Service) StoredReceived(ctx context.Context, machine, id, digest string) error {
	err := s.inStoredTeamTx(ctx, id, func(ctx context.Context, tx *db.Tx) error {
		tag, err := tx.Exec(ctx, `UPDATE team_inbox_requests r SET status='completed',completed_at=coalesce(completed_at,$4),updated_at=$4,
 decision_generation=decision_generation+CASE WHEN status='consumed' THEN 1 ELSE 0 END,
 committed_bytes=r.total_bytes,transfer_state='done',pause_reason=NULL
 WHERE r.request_id=$2 AND r.stored_machine_id=$1 AND r.manifest_digest=$3 AND r.status IN('consumed','completed')
 AND `+storedMachineAllowed+` AND `+storedAuthorized, machine, id, digest, s.now())
		if err == nil && tag.RowsAffected() == 0 {
			return ErrNotFound
		}
		if err != nil {
			return err
		}
		r, err := readTx(ctx, tx, id, "")
		if err != nil {
			return err
		}
		if err := s.queueReceiptTx(ctx, tx, r.RecipientAccount, id); err != nil {
			return err
		}
		return auditLifecycleTx(ctx, tx, r.RecipientAccount, r, "completed", id, "completed")
	})
	if err != nil {
		return err
	}
	// The receipt is committed; PruneStored retries a failed object delete and reports it.
	_ = s.DeleteStored(ctx, id)
	return nil
}

// DeleteStored is retryable: keep the manifest until every delete succeeds and
// all outstanding PUT authorities expire. No object body or file key is read.
func (s *Service) DeleteStored(ctx context.Context, id string) error {
	var m wire.Metadata
	var prefix, team string
	var until *time.Time
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// What a machine holds it deletes itself, once its next check says that the send ended (HeldRequests).
		if _, err := tx.Exec(ctx, `UPDATE team_inbox_requests SET stored_deleted_at=$2 WHERE request_id=$1 AND held_machine_id IS NOT NULL
 AND stored_deleted_at IS NULL AND status IN('declined','expired','revoked','completed')`, id, s.now()); err != nil {
			return err
		}
		var raw []byte
		err := tx.QueryRow(ctx, `SELECT stored_metadata,stored_prefix,team_id,stored_upload_until FROM team_inbox_requests
 WHERE request_id=$1 AND stored_prefix IS NOT NULL AND stored_deleted_at IS NULL AND status IN('declined','expired','revoked','completed')`, id).Scan(&raw, &prefix, &team, &until)
		if noRows(err) {
			return nil
		}
		if err != nil {
			return err
		}
		if len(raw) == 0 {
			return nil
		}
		return json.Unmarshal(raw, &m)
	})
	if err != nil || team == "" {
		return err
	}
	var store teambucket.ObjectStore
	err = s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		var err error
		store, err = s.storedBucket(ctx, tx, team)
		return err
	})
	if err != nil {
		return err
	}
	for _, p := range m.Parts {
		key, err := wire.PartKey(prefix, id, p.Index)
		if err == nil {
			err = store.Delete(ctx, key)
		}
		if err != nil {
			return fmt.Errorf("delete stored file part %d: %w", p.Index, err)
		}
	}
	if until != nil && until.After(s.now()) {
		return nil
	}
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		_, err := tx.Exec(ctx, `UPDATE team_inbox_requests SET stored_deleted_at=$2 WHERE request_id=$1 AND (stored_upload_until IS NULL OR stored_upload_until<=$2)`, id, s.now())
		return err
	})
}

func (s *Service) PruneStored(ctx context.Context) error {
	var ids []string
	err := s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		// A replayed transaction (40001) starts from the state before the first attempt.
		ids = nil
		if _, err := tx.Exec(ctx, `UPDATE team_inbox_requests r SET status=CASE WHEN expires_at<=$1 THEN 'expired' ELSE 'revoked' END,updated_at=$1
 WHERE r.request_id IN (SELECT r.request_id FROM team_inbox_requests r WHERE r.stored_prefix IS NOT NULL
 AND r.status IN('pending','approved','consumed') AND (r.expires_at<=$1 OR `+holderGone+` OR NOT (`+storedKept+`)) LIMIT 32)`, s.now()); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, `SELECT request_id FROM team_inbox_requests WHERE stored_prefix IS NOT NULL AND stored_deleted_at IS NULL
 AND status IN('declined','expired','revoked','completed') ORDER BY updated_at LIMIT 8`)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			if err := rows.Scan(&id); err != nil {
				return err
			}
			ids = append(ids, id)
		}
		return rows.Err()
	})
	if err != nil {
		return err
	}
	var failures []error
	for _, id := range ids {
		failures = append(failures, s.DeleteStored(ctx, id))
	}
	return errors.Join(failures...)
}

// CancelStored takes the sender's waiting files back: the bucket's or the holding machine's copy is deleted. What has
// arrived stays.
func (s *Service) CancelStored(ctx context.Context, sender, id string) (Request, error) {
	var out Request
	err := s.inStoredTeamTx(ctx, id, func(ctx context.Context, tx *db.Tx) error {
		r, err := readTx(ctx, tx, id, sender)
		if err != nil {
			return err
		}
		if r.SenderAccount != sender || !r.Stored {
			return ErrNotFound
		}
		if r.Status == "revoked" { // canceled already: the first answer was lost
			out = r
			return nil
		}
		tag, err := tx.Exec(ctx, `UPDATE team_inbox_requests SET status='revoked',decision_generation=decision_generation+1,updated_at=$2 WHERE request_id=$1 AND status IN('pending','approved','consumed')`, id, s.now())
		if err != nil {
			return err
		}
		if tag.RowsAffected() == 0 {
			return ErrConflict
		}
		if out, err = readTx(ctx, tx, id, sender); err != nil {
			return err
		}
		return auditLifecycleTx(ctx, tx, sender, out, "canceled", id+":cancel", "revoked")
	})
	if err != nil {
		return Request{}, err
	}
	_ = s.DeleteStored(ctx, id) // committed; PruneStored retries a failed delete and reports it
	return out, nil
}
