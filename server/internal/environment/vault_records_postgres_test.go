package environment

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/server/internal/config"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
)

func vaultRecordFixture(t *testing.T, c VaultLayerCoordinate, account, id string, revision, epoch uint64, deleted bool, writerGeneration ...uint64) string {
	t.Helper()
	return sizedVaultRecordFixture(t, c, account, id, revision, epoch, deleted, 32, writerGeneration...)
}

func sizedVaultRecordFixture(t *testing.T, c VaultLayerCoordinate, account, id string, revision, epoch uint64, deleted bool, size int, writerGeneration ...uint64) string {
	t.Helper()
	claims := vaultRecordClaims{Domain: "paperboat.environment.record", Version: 1, Issuer: "https://control.example", WorkspaceID: c.WorkspaceID, OwnerKind: c.OwnerKind, OwnerID: c.OwnerID, MachineID: c.MachineID, KeyEpoch: epoch, RecordID: id, Revision: revision, Deleted: deleted, WriterAccount: account, WriterVaultGeneration: 1, Nonce: bytes.Repeat([]byte{7}, 12)}
	if len(writerGeneration) == 1 {
		claims.WriterVaultGeneration = writerGeneration[0]
	}
	header, err := EncodeCanonical(claims)
	if err != nil {
		t.Fatal(err)
	}
	ciphertext := bytes.Repeat([]byte{19}, size)
	msg, _ := EncodeCanonical([]any{"paperboat.environment.record-signature", uint64(1), header, ciphertext})
	raw, err := EncodeCanonical(vaultRecordEnvelope{Claims: header, Ciphertext: ciphertext, Signature: ed25519.Sign(ed25519.NewKeyFromSeed(bytes.Repeat([]byte{11}, 32)), msg)})
	if err != nil {
		t.Fatal(err)
	}
	return base64.RawURLEncoding.EncodeToString(raw)
}
func TestPostgresVaultRecordsCASAtomicSnapshotAndDeletion(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Minute)
	defer cancel()
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	account := "recordowner_" + strings.ReplaceAll(time.Now().UTC().Format("20060102150405.000000000"), ".", "")
	c := VaultLayerCoordinate{WorkspaceID: "personal", OwnerKind: "personal", OwnerID: account}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		if _, err := store.SQL().ExecContext(cleanup, `DELETE FROM paperboat.environment_vault_operations WHERE account_id=$1`, account); err != nil {
			t.Error(err)
		}
		if _, err := store.SQL().ExecContext(cleanup, `DELETE FROM paperboat.environment_vault_scopes WHERE owner_id=$1`, account); err != nil {
			t.Error(err)
		}
		if _, err := store.SQL().ExecContext(cleanup, `DELETE FROM paperboat.users WHERE id=$1`, account); err != nil {
			t.Error(err)
		}
	}()
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@invalid.test','active')`, account); err != nil {
		t.Fatal(err)
	}
	service := NewService(store, "https://control.example")
	vault := passwordVaultFixture(t, "https://control.example", account, 1, make([]byte, 32))
	if _, err := service.PutPasswordVault(ctx, account, vault); err != nil {
		t.Fatal(err)
	}
	anchorRaw := vaultScopeFixture(t, fixtureScopeHeader(account, "personal", account, 1, 1, 1, make([]byte, 32)), 11)
	if _, err := service.PutVaultScope(ctx, account, "personal", "personal", account, "", VaultScopePut{OperationID: "record_anchor_" + account, Envelope: b64Vault(anchorRaw)}); err != nil {
		t.Fatal(err)
	}
	var fence uint64
	if err := store.SQL().QueryRowContext(ctx, `SELECT generation FROM paperboat.environment_vault_layer_fences WHERE owner_id=$1`, account).Scan(&fence); err != nil {
		t.Fatal(err)
	}
	ids := []string{fmt.Sprintf("%064x", 1), fmt.Sprintf("%064x", 2), fmt.Sprintf("%064x", 3)}
	put := func(op string, expected []uint64, revisions []uint64, deleted []bool) (VaultRecordsWritten, error) {
		in := VaultRecordsPut{OperationID: op + account}
		for i, revision := range revisions {
			in.Records = append(in.Records, VaultRecordMutation{ExpectedRevision: expected[i], Envelope: vaultRecordFixture(t, c, account, ids[i], revision, 1, deleted[i])})
		}
		return service.PutVaultRecords(ctx, account, c, in)
	}
	first, err := put("record_first_", []uint64{0, 0}, []uint64{1, 1}, []bool{false, false})
	if err != nil || first.Sequence != 1 || first.AfterSequence != 0 {
		t.Fatalf("firstbatch=%+v err=%v", first, err)
	}
	if replay, err := put("record_first_", []uint64{0, 0}, []uint64{1, 1}, []bool{false, false}); err != nil || replay.Sequence != first.Sequence {
		t.Fatal("lost-ACK exact replay failed", err)
	}
	envRows, err := store.SQL().QueryContext(ctx, `SELECT actor_type,coalesce(actor_user_id,''),result,resource_type,coalesce(activity_target_name,''),coalesce(metadata::text,'{}'),coalesce(changes::text,'[]')
 FROM paperboat.audit_events WHERE event_type='environment.changed' AND resource_id=$1 AND idempotency_key=$2`, account, account+":records:record_first_"+account)
	if err != nil {
		t.Fatal(err)
	}
	defer envRows.Close()
	envCount := 0
	for envRows.Next() {
		var actorType, actorID, result, resourceType, targetName, rawMeta, rawChanges string
		if err := envRows.Scan(&actorType, &actorID, &result, &resourceType, &targetName, &rawMeta, &rawChanges); err != nil {
			t.Fatal(err)
		}
		var meta map[string]any
		if err := json.Unmarshal([]byte(rawMeta), &meta); err != nil {
			t.Fatal(err)
		}
		if actorType != "user" || actorID != account || result != "success" || resourceType != "user" || targetName != "" || rawChanges != "[]" || meta["count"] != float64(2) {
			t.Fatalf("environment.changed = actor_type=%q actor_user_id=%q result=%q resource_type=%q target=%q meta=%v changes=%s", actorType, actorID, result, resourceType, targetName, meta, rawChanges)
		}
		if strings.Contains(rawMeta, ids[0]) || strings.Contains(rawMeta, ids[1]) {
			t.Fatalf("environment.changed leaked record id: %s", rawMeta)
		}
		envCount++
	}
	if envRows.Err() != nil || envCount != 1 {
		t.Fatalf("environment.changed count = %d, want 1 (%v)", envCount, envRows.Err())
	}
	frozen, err := service.ListVaultRecords(ctx, account, c, VaultRecordsQuery{Limit: 1})
	if err != nil || frozen.NextCursor == "" {
		t.Fatal("snapshot continuation missing", err)
	}
	// Updating one record must not conflict with an independent record's CAS.
	if _, err := put("record_update_", []uint64{1}, []uint64{2}, []bool{false}); err != nil {
		t.Fatal(err)
	}
	secondRecord := VaultRecordsPut{OperationID: "record_other_" + account, Records: []VaultRecordMutation{{ExpectedRevision: 1, Envelope: vaultRecordFixture(t, c, account, ids[1], 2, 1, false)}}}
	if _, err := service.PutVaultRecords(ctx, account, c, secondRecord); err != nil {
		t.Fatal("different-record edit conflicted", err)
	}
	oldPage, err := service.ListVaultRecords(ctx, account, c, VaultRecordsQuery{Limit: 1, Cursor: frozen.NextCursor})
	if err != nil || len(oldPage.Records) != 1 || oldPage.Records[0].Revision != 1 || oldPage.Sequence != 1 {
		t.Fatal("snapshot mixed concurrent edits", err)
	}
	if _, err := put("record_rollback_", []uint64{2, 0}, []uint64{3, 1}, []bool{false, false}); !errors.Is(err, ErrVersionConflict) {
		t.Fatal("stale second CAS did not reject entire batch", err)
	}
	current, err := service.GetVaultRecord(ctx, account, c, ids[0])
	if err != nil || current.Revision != 2 {
		t.Fatal("failed batch partly committed", err)
	}
	if _, err := service.ListVaultRecords(ctx, "foreign", c, VaultRecordsQuery{Limit: 1}); !errors.Is(err, ErrKeyAuthorizationRequired) {
		t.Fatal("foreign private read accepted", err)
	}
	if _, err := service.ListVaultRecords(ctx, account, c, VaultRecordsQuery{Limit: 1, Cursor: frozen.NextCursor + "x"}); err == nil {
		t.Fatal("tampered cursor accepted")
	}
	deletion := VaultRecordsPut{OperationID: "record_delete_" + account, Records: []VaultRecordMutation{{ExpectedRevision: 2, Envelope: vaultRecordFixture(t, c, account, ids[0], 3, 1, true)}}}
	deleted, err := service.PutVaultRecords(ctx, account, c, deletion)
	if err != nil {
		t.Fatal(err)
	}
	delta, err := service.ListVaultRecords(ctx, account, c, VaultRecordsQuery{Limit: 200, AfterSequence: first.Sequence})
	if err != nil || len(delta.Records) != 2 || delta.Sequence != deleted.Sequence || !delta.Records[0].Deleted {
		t.Fatal("delta omitted deletion or independent edit", err)
	}
	var afterFence uint64
	if err := store.SQL().QueryRowContext(ctx, `SELECT generation FROM paperboat.environment_vault_layer_fences WHERE owner_id=$1`, account).Scan(&afterFence); err != nil || afterFence != fence {
		t.Fatal("ordinary record edit revoked key grant", err)
	}
	assertWorkspaceRecords(ctx, t, store, service, account, ids[1])
	service.SetClock(func() time.Time { return time.Now().UTC().Add(11 * time.Minute) })
	if _, err := service.ListVaultRecords(ctx, account, c, VaultRecordsQuery{Limit: 1, Cursor: frozen.NextCursor}); !errors.Is(err, ErrVaultRecordCursorExpired) {
		t.Fatal("expired snapshot cursor accepted", err)
	}
	// Anchor replacement and record rotation are one transaction: stale sequence
	// or incomplete preservation must leave the old epoch entirely intact.
	live, err := service.GetVaultRecord(ctx, account, c, ids[1])
	if err != nil {
		t.Fatal(err)
	}
	rotate := func(expected, epoch uint64, documents, envelopes []string, loss bool) error {
		return store.InReadCommittedTx(ctx, func(ctx context.Context, tx *db.Tx) error {
			if err := lockVaultWorkspace(ctx, tx, true, c.WorkspaceID, account); err != nil {
				return err
			}
			writer, err := service.vaultMetadataTx(ctx, tx, account)
			if err != nil {
				return err
			}
			old, err := readVaultScopeWorkspaceTx(ctx, tx, c.WorkspaceID, c.OwnerKind, c.OwnerID, c.MachineID)
			if err != nil {
				return err
			}
			id, err := hex.DecodeString(strings.TrimPrefix(old.DocumentID, "sha256:"))
			if err != nil {
				return err
			}
			next, err := parseVaultScope(vaultScopeFixture(t, fixtureScopeHeader(account, "personal", account, 1, epoch, old.Revision+1, id[:]), 11), service.passwordVaultIssuer, writer)
			if err != nil {
				return err
			}
			if err := writeVaultScopeTx(ctx, tx, next, writer.WriterPublicKey[:]); err != nil {
				return err
			}
			return service.RebuildVaultRecordsTx(ctx, tx, c, expected, documents, epoch, writer, envelopes, loss)
		})
	}
	newID := fmt.Sprintf("%064x", 4)
	newEnvelope := vaultRecordFixture(t, c, account, newID, 1, 2, false)
	if err := rotate(deleted.Sequence-1, 2, []string{live.DocumentID}, []string{newEnvelope}, false); !errors.Is(err, ErrVersionConflict) {
		t.Fatal("stale rotation accepted", err)
	}
	if err := rotate(deleted.Sequence, 2, []string{live.DocumentID}, nil, false); !errors.Is(err, ErrProtocolInvalid) {
		t.Fatal("preserving rotation lost a record", err)
	}
	if _, err := service.GetVaultRecord(ctx, account, c, ids[1]); err != nil {
		t.Fatal("failed rotation modified old epoch", err)
	}
	if err := rotate(deleted.Sequence, 2, []string{live.DocumentID}, []string{newEnvelope}, false); err != nil {
		t.Fatal(err)
	}
	var rotatedEpoch uint64
	var rotatedCount int
	if err := store.SQL().QueryRowContext(ctx, `SELECT key_epoch,(SELECT count(*) FROM paperboat.environment_vault_record_versions WHERE owner_id=$1) FROM paperboat.environment_vault_record_heads WHERE owner_id=$1`, account).Scan(&rotatedEpoch, &rotatedCount); err != nil || rotatedEpoch != 2 || rotatedCount != 1 {
		t.Fatal("rotation retained old records or tombstones", err)
	}
	if err := rotate(1, 3, nil, nil, true); err != nil {
		t.Fatal("total loss reset failed", err)
	}
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.environment_vault_record_versions WHERE owner_id=$1`, account).Scan(&rotatedCount); err != nil || rotatedCount != 0 {
		t.Fatal("total loss reset retained records", err)
	}
	// 1,000 variables are written in one request and get their new key in one.
	// The rotations above replaced only this scope; a write also needs the account's Personal epoch to match it.
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.environment_vault_personal_epochs(account_id,key_epoch) VALUES($1,3)`, account); err != nil {
		t.Fatal(err)
	}
	const many = 1000
	write := VaultRecordsPut{OperationID: "record_many_" + account}
	var renewed []string
	for i := range many {
		write.Records = append(write.Records, VaultRecordMutation{Envelope: vaultRecordFixture(t, c, account, fmt.Sprintf("%064x", i+10), 1, 3, false)})
		renewed = append(renewed, vaultRecordFixture(t, c, account, fmt.Sprintf("%064x", i+5000), 1, 4, false))
	}
	written, err := service.PutVaultRecords(ctx, account, c, write)
	if err != nil {
		t.Fatal("writing 1,000 records:", err)
	}
	var documents []string
	for cursor := ""; len(documents) == 0 || cursor != ""; {
		page, err := service.ListVaultRecords(ctx, account, c, VaultRecordsQuery{Limit: 200, Cursor: cursor})
		if err != nil {
			t.Fatal(err)
		}
		for _, record := range page.Records {
			documents = append(documents, record.DocumentID)
		}
		cursor = page.NextCursor
	}
	if err := rotate(written.Sequence, 4, documents[1:], renewed[1:], false); !errors.Is(err, ErrVersionConflict) {
		t.Fatal("a rotation that leaves one of 1,000 records behind was accepted", err)
	}
	if err := rotate(written.Sequence, 4, documents, renewed, false); err != nil {
		t.Fatal("rotating 1,000 records:", err)
	}
	if err := store.SQL().QueryRowContext(ctx, `SELECT count(*) FROM paperboat.environment_vault_record_versions WHERE owner_id=$1 AND key_epoch=4`, account).Scan(&rotatedCount); err != nil || rotatedCount != many {
		t.Fatalf("%d records under the new key, err %v", rotatedCount, err)
	}

}

// Tombstones of removed variables stay as current heads, so the record count of a scope has no cap of its own.
func TestPostgresVaultRecordsCurrentInventoryAndHistoryBudgets(t *testing.T) {
	dsn := os.Getenv("PAPERBOAT_TEST_DATABASE_DSN")
	if dsn == "" {
		t.Skip("isolated PostgreSQL required")
	}
	if err := db.ValidateIsolatedTestDSN(dsn, os.Getenv("PAPERBOAT_DATABASE_DSN")); err != nil {
		t.Fatal(err)
	}
	store, err := db.Open(config.Database{Driver: "postgres", DSN: dsn})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Minute)
	defer cancel()
	if err := db.Migrate(context.Background(), store); err != nil {
		t.Fatal(err)
	}
	account := "recordmany_" + strings.ReplaceAll(time.Now().UTC().Format("20060102150405.000000000"), ".", "")
	c := VaultLayerCoordinate{WorkspaceID: "personal", OwnerKind: "personal", OwnerID: account}
	defer func() {
		cleanup, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer cancel()
		for _, q := range []string{`DELETE FROM paperboat.environment_vault_operations WHERE account_id=$1`, `DELETE FROM paperboat.environment_vault_scopes WHERE owner_id=$1`, `DELETE FROM paperboat.users WHERE id=$1`} {
			if _, err := store.SQL().ExecContext(cleanup, q, account); err != nil {
				t.Error(err)
			}
		}
	}()
	if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.users(id,workos_subject,primary_email,status) VALUES($1,$1,$1||'@invalid.test','active')`, account); err != nil {
		t.Fatal(err)
	}
	service := NewService(store, "https://control.example")
	if _, err := service.PutPasswordVault(ctx, account, passwordVaultFixture(t, "https://control.example", account, 1, make([]byte, 32))); err != nil {
		t.Fatal(err)
	}
	anchorRaw := vaultScopeFixture(t, fixtureScopeHeader(account, "personal", account, 1, 1, 1, make([]byte, 32)), 11)
	if _, err := service.PutVaultScope(ctx, account, "personal", "personal", account, "", VaultScopePut{OperationID: "many_anchor_" + account, Envelope: b64Vault(anchorRaw)}); err != nil {
		t.Fatal(err)
	}
	firstID := fmt.Sprintf("%064x", 1)
	if _, err := service.PutVaultRecords(ctx, account, c, VaultRecordsPut{
		OperationID: "first_" + account,
		Records:     []VaultRecordMutation{{Envelope: vaultRecordFixture(t, c, account, firstID, 1, 1, true)}},
	}); err != nil {
		t.Fatal(err)
	}

	// Seed a large, authenticated current inventory at one watermark. The public
	// writes below prove admission and pruning without replaying every seed batch.
	var ids, documents []string
	var envelopes [][]byte
	for held := 0; held <= MaximumVaultRecordHistoryBytes; {
		id := fmt.Sprintf("%064x", len(ids)+2)
		raw, err := base64.RawURLEncoding.DecodeString(vaultRecordFixture(t, c, account, id, 1, 1, true))
		if err != nil {
			t.Fatal(err)
		}
		ids = append(ids, id)
		documents = append(documents, fmt.Sprintf("sha256:%x", sha256.Sum256(raw)))
		envelopes = append(envelopes, raw)
		held += len(raw)
	}
	writer := ed25519.NewKeyFromSeed(bytes.Repeat([]byte{11}, 32)).Public().(ed25519.PublicKey)
	if _, err := store.Pool().Exec(ctx, `INSERT INTO paperboat.environment_vault_record_versions
 (workspace_id,owner_kind,owner_id,machine_id,key_epoch,record_id,revision,deleted,sequence,document_id,envelope,ciphertext_bytes,writer_public)
 SELECT $1,$2,$3,$4,1,record_id,1,true,1,document_id,envelope,32,$5
 FROM unnest($6::text[],$7::text[],$8::bytea[]) AS seed(record_id,document_id,envelope)`,
		c.WorkspaceID, c.OwnerKind, c.OwnerID, c.MachineID, []byte(writer), ids, documents, envelopes); err != nil {
		t.Fatal(err)
	}

	// Superseded large values still exhaust history and force stale snapshots to refresh.
	const liveRecords = 8
	for revision := uint64(1); revision <= 20; revision++ {
		in := VaultRecordsPut{OperationID: fmt.Sprintf("history_%d_%s", revision, account)}
		for i := range liveRecords {
			id := fmt.Sprintf("%064x", len(ids)+i+2)
			in.Records = append(in.Records, VaultRecordMutation{
				ExpectedRevision: revision - 1,
				Envelope:         sizedVaultRecordFixture(t, c, account, id, revision, 1, false, 30000),
			})
		}
		if _, err := service.PutVaultRecords(ctx, account, c, in); err != nil {
			t.Fatalf("write live revision %d: %v", revision, err)
		}
	}
	through := uint64(2)
	if _, err := service.ListVaultRecords(ctx, account, c, VaultRecordsQuery{Limit: 1, ThroughSequence: &through}); !errors.Is(err, ErrVaultRecordCursorExpired) {
		t.Fatalf("snapshot with pruned history: %v", err)
	}
	id := fmt.Sprintf("%064x", len(ids)+2)
	if record, err := service.GetVaultRecord(ctx, account, c, id); err != nil || record.Revision != 20 {
		t.Fatalf("current revision = %d, err = %v", record.Revision, err)
	}

}

// assertWorkspaceRecords checks the one list of everything an account can read: the live records of every place, in
// pages, without a removed variable, a removed machine's values or another account's.
func assertWorkspaceRecords(ctx context.Context, t *testing.T, store *db.DB, service *Service, account, live string) {
	t.Helper()
	list, err := service.ListVaultWorkspaceRecords(ctx, account, "personal", "", 200)
	if err != nil || len(list.Records) != 1 || list.Records[0].RecordID != live || list.Records[0].Revision != 2 || list.NextCursor != "" {
		t.Fatalf("workspace list = %d records, cursor %q, err %v; want the one live record", len(list.Records), list.NextCursor, err)
	}
	machines := []string{"machine_a_" + account, "machine_b_" + account}
	defer func() {
		if _, err := store.SQL().ExecContext(context.WithoutCancel(ctx), `DELETE FROM paperboat.environment_vault_scopes WHERE machine_id=ANY($1)`, machines); err != nil {
			t.Error(err)
		}
		if _, err := store.SQL().ExecContext(context.WithoutCancel(ctx), `DELETE FROM paperboat.user_machines WHERE id=ANY($1)`, machines); err != nil {
			t.Error(err)
		}
	}()
	const each = 1000 // F21-170: there is no limit on the number, only on the size
	for _, machine := range machines {
		if _, err := store.SQL().ExecContext(ctx, `INSERT INTO paperboat.user_machines (id,user_id,environment_id,platform,architecture,workspace_root,state,seat_state) VALUES ($1,$2,$3,'linux','amd64','/list','offline','released')`, machine, account, "environment_"+machine); err != nil {
			t.Fatal(err)
		}
		c := VaultLayerCoordinate{WorkspaceID: "personal", OwnerKind: "personal", OwnerID: account, MachineID: machine}
		header := fixtureScopeHeader(account, "personal", account, 1, 1, 1, make([]byte, 32))
		header.MachineID = machine
		if _, err := service.PutVaultScope(ctx, account, "personal", "personal", account, machine, VaultScopePut{OperationID: "record_anchor_" + machine, Envelope: b64Vault(vaultScopeFixture(t, header, 11))}); err != nil {
			t.Fatal(err)
		}
		in := VaultRecordsPut{OperationID: "record_list_" + machine}
		for i := range each {
			in.Records = append(in.Records, VaultRecordMutation{Envelope: vaultRecordFixture(t, c, account, fmt.Sprintf("%064x", i+1), 1, 1, false)})
		}
		if _, err := service.PutVaultRecords(ctx, account, c, in); err != nil {
			t.Fatal(err)
		}
		more := VaultRecordsPut{OperationID: "record_more_" + machine}
		for i := range 8 { // 240,000 bytes beside the 32,000 there: over 256 KiB
			more.Records = append(more.Records, VaultRecordMutation{Envelope: sizedVaultRecordFixture(t, c, account, fmt.Sprintf("%064x", each+i+1), 1, 1, false, 30000)})
		}
		if _, err := service.PutVaultRecords(ctx, account, c, more); !errors.Is(err, ErrLimitExceeded) {
			t.Fatalf("more than 256 KiB in one place: %v, want ErrLimitExceeded", err)
		}
	}
	allPages := func() map[string]bool {
		t.Helper()
		seen := map[string]bool{}
		cursor := ""
		for page := 0; page == 0 || cursor != ""; page++ {
			list, err := service.ListVaultWorkspaceRecords(ctx, account, "personal", cursor, 200)
			if err != nil || page > 10 {
				t.Fatalf("page %d: %v", page, err)
			}
			for _, record := range list.Records {
				seen[record.MachineID+" "+record.RecordID] = true
			}
			cursor = list.NextCursor
		}
		return seen
	}
	if seen := allPages(); len(seen) != 1+2*each {
		t.Fatalf("the pages held %d different records, want %d", len(seen), 1+2*each)
	}
	if _, err := store.SQL().ExecContext(ctx, `UPDATE paperboat.user_machines SET deleted_at=now() WHERE id=$1`, machines[0]); err != nil {
		t.Fatal(err)
	}
	seen := allPages()
	if len(seen) != 1+each {
		t.Fatalf("after a machine was removed the pages held %d different records, want %d", len(seen), 1+each)
	}
	for record := range seen {
		if strings.HasPrefix(record, machines[0]+" ") {
			t.Fatalf("the list holds a removed machine's record %q", record)
		}
	}
	if foreign, err := service.ListVaultWorkspaceRecords(ctx, "foreign", "personal", "", 200); err != nil || len(foreign.Records) != 0 {
		t.Fatalf("another account was given %d records, err %v", len(foreign.Records), err)
	}
	if _, err := service.ListVaultWorkspaceRecords(ctx, account, "someone-elses-team", "", 200); err == nil {
		t.Fatal("a workspace the account is not in got a list")
	}
	if _, err := service.ListVaultWorkspaceRecords(ctx, account, "personal", "not a cursor", 200); !errors.Is(err, ErrProtocolInvalid) {
		t.Fatal("a malformed cursor was accepted", err)
	}
}
