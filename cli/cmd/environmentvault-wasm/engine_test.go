package main

import (
	"bytes"
	"context"
	"encoding/json"
	"github.com/pinksaucepasta/paperboat/cli/internal/dotenv"
	env "github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem/hybridkemtest"
	"os"
	"strconv"
	"strings"
	"testing"
)

func stateFrom(t *testing.T, raw []byte) vaultState {
	t.Helper()
	h, _, err := env.InspectPasswordVault(raw)
	if err != nil {
		t.Fatal(err)
	}
	return vaultState{Issuer: h.Issuer, Account: h.AccountID, Generation: h.Generation, DocumentID: digest(h.ID), Envelope: encoded(raw)}
}

func createAnchor(t *testing.T, e *engine, v vaultState, workspace, kind, owner, machine string) scopeState {
	t.Helper()
	out, err := e.run(context.Background(), request{Action: "scope-create", Vault: v, WorkspaceID: workspace, Kind: kind, Owner: owner, Machine: machine})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := decode(out.(map[string]string)["envelope"])
	if err != nil {
		t.Fatal(err)
	}
	protection, err := env.PasswordVaultProtection(e.raw)
	if err != nil {
		t.Fatal(err)
	}
	scope, err := env.ParseVaultScope(raw, protection.WriterPublic)
	if err != nil {
		t.Fatal(err)
	}
	c := scope.Claims
	return scopeState{WorkspaceID: c.WorkspaceID, WriterPublic: encoded(protection.WriterPublic), OwnerKind: c.OwnerKind, OwnerID: c.OwnerID, MachineID: c.MachineID, KeyEpoch: c.KeyEpoch, Revision: c.Revision, DocumentID: digest(scope.ID), Envelope: encoded(raw)}
}

// writeBatch runs records-write for anchor's place and returns the new records as the server would list them.
func writeBatch(t *testing.T, e *engine, v vaultState, anchor scopeState, r request) []recordState {
	t.Helper()
	r.Action, r.Vault, r.Scope = "records-write", v, &anchor
	r.WorkspaceID, r.Kind, r.Owner, r.Machine = anchor.WorkspaceID, anchor.OwnerKind, anchor.OwnerID, anchor.MachineID
	out, err := e.run(context.Background(), r)
	if err != nil {
		t.Fatal(err)
	}
	encodedReply, err := json.Marshal(out)
	if err != nil {
		t.Fatal(err)
	}
	var reply struct {
		Records []struct {
			Expected uint64 `json:"expected_revision"`
			Envelope string `json:"envelope"`
		} `json:"records"`
	}
	if err := json.Unmarshal(encodedReply, &reply); err != nil {
		t.Fatal(err)
	}
	previous := map[string]uint64{}
	for _, record := range r.Records {
		previous[record.RecordID] = record.Revision
	}
	writer, err := decode(anchor.WriterPublic)
	if err != nil {
		t.Fatal(err)
	}
	states := make([]recordState, 0, len(reply.Records))
	for _, sealed := range reply.Records {
		raw, err := decode(sealed.Envelope)
		if err != nil {
			t.Fatal(err)
		}
		document, err := env.ParseVaultRecord(raw, writer)
		if err != nil {
			t.Fatal(err)
		}
		c := document.Claims
		if sealed.Expected != previous[c.RecordID] || c.Revision != sealed.Expected+1 {
			t.Fatal("record write returned the wrong compare-and-swap revision")
		}
		states = append(states, recordState{WorkspaceID: c.WorkspaceID, Kind: c.OwnerKind, Owner: c.OwnerID, Machine: c.MachineID, Epoch: c.KeyEpoch, RecordID: c.RecordID, Revision: c.Revision, Deleted: c.Deleted, DocumentID: digest(document.ID), WriterPublic: anchor.WriterPublic, Envelope: encoded(raw)})
	}
	return states
}

func writeRecord(t *testing.T, e *engine, v vaultState, anchor scopeState, name, value string, previous *recordState) recordState {
	t.Helper()
	r := request{Values: []dotenv.Variable{{Name: name, Value: value}}}
	if previous != nil {
		r.Records = []recordState{*previous}
	}
	states := writeBatch(t, e, v, anchor, r)
	if len(states) != 1 || previous != nil && states[0].RecordID != previous.RecordID {
		t.Fatal("an update used another record")
	}
	return states[0]
}

func readRecord(t *testing.T, e *engine, v vaultState, record recordState) (string, string, bool) {
	t.Helper()
	out, err := e.run(context.Background(), request{Action: "record-names", Vault: v, Records: []recordState{record}})
	if err != nil {
		t.Fatal(err)
	}
	names := out.(map[string]any)["names"].([]recordName)
	if len(out.(map[string]any)) != 1 || len(names) != 1 {
		t.Fatalf("record-names must return only names, got %v", out)
	}
	data := names[0]
	// Values are checked natively with the engine's own keys; the engine API never returns them.
	root, epoch, err := e.recordRoot(record.Kind, record.Owner)
	if err != nil {
		t.Fatal(err)
	}
	key, err := env.VaultRecordKey(root, record.WorkspaceID, record.Kind, record.Owner, record.Machine, epoch)
	if err != nil {
		t.Fatal(err)
	}
	parsed, err := recordDocument(record)
	if err != nil {
		t.Fatal(err)
	}
	_, value, err := env.OpenVaultRecord(context.Background(), parsed, key)
	if err != nil {
		t.Fatal(err)
	}
	return data.Name, string(value), data.Deleted
}

func TestBrowserVaultNativeInteroperabilityAndFencing(t *testing.T) {
	ctx := context.Background()
	e := &engine{}
	defer e.clear()
	_, err := e.run(ctx, request{Action: "initialize", Vault: vaultState{Issuer: "https://control.example", Account: "account-one"}, Password: "test browser password"})
	if err != nil {
		t.Fatal(err)
	}
	initial := stateFrom(t, e.pendingRaw)
	if _, err := e.run(ctx, request{Action: "commit", Vault: initial}); err != nil {
		t.Fatal(err)
	}
	anchor := createAnchor(t, e, initial, "personal", "personal", initial.Account, "")
	record := writeRecord(t, e, initial, anchor, "TOKEN", "private-value", nil)
	raw, _ := decode(anchor.Envelope)
	protection, _ := env.PasswordVaultProtection(e.raw)
	scope, err := env.ParseVaultScope(raw, protection.WriterPublic)
	if err != nil {
		t.Fatal(err)
	}
	values, err := env.OpenVaultScope(ctx, scope, e.keys.PersonalKey)
	if err != nil || len(values) != 0 {
		t.Fatalf("native empty anchor read failed: %v", err)
	}
	for _, v := range values {
		clear(v)
	}
	recordKey, err := env.VaultRecordKey(e.keys.PersonalKey, "personal", "personal", initial.Account, "", e.keys.PersonalEpoch)
	if err != nil {
		t.Fatal(err)
	}
	document, err := recordDocument(record)
	if err != nil {
		clear(recordKey)
		t.Fatal(err)
	}
	nativeName, nativeValue, err := env.OpenVaultRecord(ctx, document, recordKey)
	clear(recordKey)
	if err != nil || nativeName != "TOKEN" || string(nativeValue) != "private-value" {
		clear(nativeValue)
		t.Fatalf("native record read failed: %v", err)
	}
	clear(nativeValue)
	name, value, deleted := readRecord(t, e, initial, record)
	if name != "TOKEN" || value != "private-value" || deleted {
		t.Fatal("native record read returned incorrect value")
	}
	updatedRecord := writeRecord(t, e, initial, anchor, "TOKEN", "updated-value", &record)
	if updatedRecord.Revision != record.Revision+1 {
		t.Fatal("record update did not advance its revision")
	}
	if gotName, gotValue, wasDeleted := readRecord(t, e, initial, updatedRecord); gotName != "TOKEN" || gotValue != "updated-value" || wasDeleted {
		t.Fatal("updated record did not replace the prior value")
	}
	if _, err := e.run(ctx, request{Action: "records-write", Vault: initial, Scope: &anchor, WorkspaceID: "personal", Kind: "personal", Owner: "other-account", Values: []dotenv.Variable{{Name: "TOKEN"}}}); err == nil {
		t.Fatal("cross account accepted")
	}
	if _, err := e.run(ctx, request{Action: "password", Vault: initial, Password: "replacement password"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.run(ctx, request{Action: "records-write", Vault: initial, Scope: &anchor, WorkspaceID: "personal", Kind: "personal", Owner: initial.Account, Values: []dotenv.Variable{{Name: "LATE", Value: "secret"}}}); err == nil {
		t.Fatal("mutation while publication pending accepted")
	}
	next := stateFrom(t, e.pendingRaw)
	if _, err := e.run(ctx, request{Action: "commit", Vault: next}); err != nil {
		t.Fatal(err)
	}
	if _, err := env.OpenPasswordVault(ctx, e.head, []byte("test browser password"), e.raw); err == nil {
		t.Fatal("old password accepted")
	}
	payload, err := env.OpenPasswordVault(ctx, e.head, []byte("replacement password"), e.raw)
	if err != nil {
		t.Fatal(err)
	}
	clear(payload)
	if _, err := e.run(ctx, request{Action: "record-names", Vault: initial}); err == nil {
		t.Fatal("stale vault accepted")
	}
	if _, err := e.run(ctx, request{Action: "lock"}); err != nil || len(e.keys.PersonalKey) > 0 || len(e.raw) > 0 {
		t.Fatal("lock retains keys")
	}
}

func initialized(t *testing.T) (*engine, vaultState) {
	t.Helper()
	e := &engine{}
	_, err := e.run(context.Background(), request{Action: "initialize", Vault: vaultState{Issuer: "https://control.example", Account: "account-one"}, Password: "browser password"})
	if err != nil {
		t.Fatal(err)
	}
	v := stateFrom(t, e.pendingRaw)
	if _, err = e.run(context.Background(), request{Action: "commit", Vault: v}); err != nil {
		t.Fatal(err)
	}
	return e, v
}
func TestBrowserTeamMembershipAndNativeScope(t *testing.T) {
	ctx := context.Background()
	e, v := initialized(t)
	defer e.clear()
	team := teamState{ID: "team-one", Owner: v.Account, Generation: 1}
	result, err := e.run(ctx, request{Action: "team-create", Vault: v, Team: &team, Owner: team.ID, Membership: 1, Operation: "operation-team"})
	if err != nil {
		t.Fatal(err)
	}
	payload := result.(map[string]any)
	raw, _ := decode(payload["scope_envelope"].(string))
	protection, _ := env.PasswordVaultProtection(e.raw)
	scope, err := env.ParseVaultScope(raw, protection.WriterPublic)
	if err != nil {
		t.Fatal(err)
	}
	next := stateFrom(t, e.pendingRaw)
	if _, err = e.run(ctx, request{Action: "commit", Vault: next}); err != nil {
		t.Fatal(err)
	}
	// Replaying a verified commit after an acknowledgement failure must be safe.
	if _, err = e.run(ctx, request{Action: "commit", Vault: next}); err != nil {
		t.Fatal(err)
	}
	team.Epoch = 1
	team.Members = []teamMember{{AccountID: v.Account, MembershipGeneration: 1, Role: "owner", Active: true, EnvPermission: "write", GrantEpoch: 1}}
	team.Scope = scopeState{WorkspaceID: team.ID, OwnerKind: "team", OwnerID: team.ID, KeyEpoch: 1, Revision: 1, DocumentID: digest(scope.ID), Envelope: encoded(raw), WriterPublic: encoded(protection.WriterPublic)}
	teamRecord := writeRecord(t, e, next, team.Scope, "TEAM_TOKEN", "private", nil)
	team.Members[0].MembershipGeneration = 2
	if _, _, err = e.teamKey(team, "read"); err == nil {
		t.Fatal("stale membership accepted")
	}
	team.Members[0].MembershipGeneration = 1
	team.Members[0].EnvPermission = "read"
	if _, _, err = e.teamKey(team, "write"); err == nil {
		t.Fatal("read-only mutation accepted")
	}
	if gotName, gotValue, deleted := readRecord(t, e, next, teamRecord); gotName != "TEAM_TOKEN" || gotValue != "private" || deleted {
		t.Fatal("team record did not retain its encrypted value")
	}
}
func TestBrowserResetRejectsInvalidInventoryAndReplacesKeys(t *testing.T) {
	ctx := context.Background()
	e, v := initialized(t)
	defer e.clear()
	oldKey := append([]byte(nil), e.keys.PersonalKey...)
	defer clear(oldKey)
	bad := scopeState{WorkspaceID: "personal", OwnerKind: "personal", OwnerID: "another-account", KeyEpoch: 1, Revision: 1}
	if _, err := e.run(ctx, request{Action: "reset-vault", Vault: v, Password: "new password", KeyEpoch: 1, Inventory: []scopeState{bad}}); err == nil {
		t.Fatal("foreign reset scope accepted")
	}
	if len(e.pendingRaw) != 0 || len(e.keys.PersonalKey) != 0 {
		t.Fatal("failed reset retained keys")
	}
	if _, err := e.run(ctx, request{Action: "unlock", Vault: v, Password: "browser password"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.run(ctx, request{Action: "reset-vault", Vault: v, Password: "new password", KeyEpoch: 1}); err != nil {
		t.Fatal(err)
	}
	next := stateFrom(t, e.pendingRaw)
	if _, err := e.run(ctx, request{Action: "commit", Vault: next}); err != nil {
		t.Fatal(err)
	}
	if e.keys.PersonalEpoch != 2 || string(oldKey) == string(e.keys.PersonalKey) {
		t.Fatal("reset preserved lost key")
	}
	if _, err := env.OpenPasswordVault(ctx, e.head, []byte("browser password"), e.raw); err == nil {
		t.Fatal("reset retained old password")
	}
	if _, err := e.run(ctx, request{Action: "record-names", Vault: v}); err == nil {
		t.Fatal("stale vault accepted after reset")
	}
	// Switching account must immediately erase unlocked key material.
	other := next
	other.Account = "account-two"
	if _, err := e.run(ctx, request{Action: "record-names", Vault: other}); err == nil {
		t.Fatal("account switch accepted")
	}
	if len(e.keys.PersonalKey) != 0 {
		t.Fatal("account switch retained keys")
	}
}
func TestBrowserPersonalRotationPreservesNativeRecords(t *testing.T) {
	ctx := context.Background()
	e, v := initialized(t)
	defer e.clear()
	anchor := createAnchor(t, e, v, "personal", "personal", v.Account, "")
	oldRecord := writeRecord(t, e, v, anchor, "TOKEN", "preserved", nil)
	oldRecord.Sequence = 1
	raw, _ := decode(anchor.Envelope)
	protection, _ := env.PasswordVaultProtection(e.raw)
	doc, err := env.ParseVaultScope(raw, protection.WriterPublic)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = e.run(ctx, request{Action: "personal-rotate", Vault: v, KeyEpoch: 1, Inventory: []scopeState{anchor}}); err != nil {
		t.Fatal(err)
	}
	out, err := e.run(ctx, request{Action: "personal-rotate-scope", Vault: v, Scope: &anchor, RecordSequence: 1, Records: []recordState{oldRecord}})
	if err != nil {
		t.Fatal(err)
	}
	nextRaw, _ := decode(out.(map[string]any)["envelope"].(string))
	nextProtection, _ := env.PasswordVaultProtection(e.pendingRaw)
	nextDoc, err := env.ParseVaultScope(nextRaw, nextProtection.WriterPublic)
	if err != nil {
		t.Fatal(err)
	}
	values, err := env.OpenVaultScope(ctx, nextDoc, e.pendingKeys.PersonalKey)
	if err != nil || len(values) != 0 {
		t.Fatal("rotation produced a non-empty anchor")
	}
	for _, value := range values {
		clear(value)
	}
	if nextDoc.Claims.KeyEpoch != 2 || nextDoc.Claims.Revision != 2 || nextDoc.Claims.WriterVaultGeneration != 2 {
		t.Fatal("rotation scope fencing incorrect")
	}
	replacement := out.(map[string]any)["records"].(recordReplacement)
	if replacement.ExpectedSequence != 1 || len(replacement.DocumentIDs) != 1 || replacement.DocumentIDs[0] != oldRecord.DocumentID || len(replacement.Envelopes) != 1 {
		t.Fatal("rotation did not return the expected record replacement")
	}
	nextRecordRaw, err := decode(replacement.Envelopes[0])
	if err != nil {
		t.Fatal(err)
	}
	nextRecordDoc, err := env.ParseVaultRecord(nextRecordRaw, nextProtection.WriterPublic)
	if err != nil {
		t.Fatal(err)
	}
	c := nextRecordDoc.Claims
	nextRecord := recordState{WorkspaceID: c.WorkspaceID, Kind: c.OwnerKind, Owner: c.OwnerID, Machine: c.MachineID, Epoch: c.KeyEpoch, RecordID: c.RecordID, Revision: c.Revision, Deleted: c.Deleted, Sequence: 1, DocumentID: digest(nextRecordDoc.ID), WriterPublic: encoded(nextProtection.WriterPublic), Envelope: encoded(nextRecordRaw)}
	next := stateFrom(t, e.pendingRaw)
	if _, err = e.run(ctx, request{Action: "commit", Vault: next}); err != nil {
		t.Fatal(err)
	}
	if name, value, deleted := readRecord(t, e, next, nextRecord); name != "TOKEN" || value != "preserved" || deleted {
		t.Fatal("rotation lost encrypted record value")
	}
	if _, err = env.OpenVaultScope(ctx, doc, e.keys.PersonalKey); err == nil {
		t.Fatal("new key opened old epoch ciphertext")
	}
}
func TestBrowserTeamGrantAcceptAndRotation(t *testing.T) {
	ctx := context.Background()
	alice, a := initialized(t)
	defer alice.clear()
	bob := &engine{}
	defer bob.clear()
	if _, err := bob.run(ctx, request{Action: "initialize", Vault: vaultState{Issuer: a.Issuer, Account: "account-bob"}, Password: "bob password"}); err != nil {
		t.Fatal(err)
	}
	b := stateFrom(t, bob.pendingRaw)
	if _, err := bob.run(ctx, request{Action: "commit", Vault: b}); err != nil {
		t.Fatal(err)
	}
	team := teamState{ID: "team-one", Owner: a.Account, Generation: 1}
	out, err := alice.run(ctx, request{Action: "team-create", Vault: a, Team: &team, Owner: team.ID, Membership: 1, Operation: "operation-create"})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := decode(out.(map[string]any)["scope_envelope"].(string))
	writer, _ := env.PasswordVaultProtection(alice.raw)
	scope, err := env.ParseVaultScope(raw, writer.WriterPublic)
	if err != nil {
		t.Fatal(err)
	}
	a = stateFrom(t, alice.pendingRaw)
	if _, err = alice.run(ctx, request{Action: "commit", Vault: a}); err != nil {
		t.Fatal(err)
	}
	team.Epoch = 1
	team.Generation = 2
	team.Members = []teamMember{{AccountID: a.Account, MembershipGeneration: 1, Role: "owner", Active: true, EnvPermission: "write", GrantEpoch: 1}, {AccountID: b.Account, MembershipGeneration: 1, Role: "member", Active: true, EnvPermission: "read", GrantEpoch: 1}}
	team.Scope = scopeState{WorkspaceID: team.ID, OwnerKind: "team", OwnerID: team.ID, KeyEpoch: 1, Revision: 1, DocumentID: digest(scope.ID), Envelope: encoded(raw), WriterPublic: encoded(writer.WriterPublic)}
	teamRecord := writeRecord(t, alice, a, team.Scope, "SHARED_TOKEN", "shared value", nil)
	teamRecord.Sequence = 1
	team.RecordSequence = 1
	if out, err := bob.run(ctx, request{Action: "record-names", Vault: b, Records: []recordState{teamRecord}}); err != nil || out.(map[string]any)["names"].([]recordName)[0].Name != "" {
		t.Fatal("team record opened before accepting its grant")
	}
	bobPublic, _ := hybridkemtest.KeyOf(bob.keys.SharingPrivate)
	sharing := sharingState{Account: b.Account, Generation: b.Generation, Public: encoded(bobPublic.Public)}
	out, err = alice.run(ctx, request{Action: "team-grant", Vault: a, Team: &team, Owner: team.ID, Recipient: b.Account, Operation: "operation-grant", Sharing: []sharingState{sharing}})
	if err != nil {
		t.Fatal(err)
	}
	grantRaw, _ := decode(out.(map[string]any)["grant_envelope"].(string))
	grant, err := env.ParseTeamGrant(grantRaw, writer.WriterPublic)
	if err != nil {
		t.Fatal(err)
	}
	item := grantState{Team: team.ID, Membership: 1, Epoch: 1, Document: digest(grant.ID), Envelope: encoded(grantRaw), Writer: encoded(writer.WriterPublic)}
	if _, err = bob.run(ctx, request{Action: "team-accept", Vault: b, Team: &team, Owner: team.ID, Operation: "operation-accept", Grant: &item}); err != nil {
		t.Fatal(err)
	}
	b = stateFrom(t, bob.pendingRaw)
	if _, err = bob.run(ctx, request{Action: "commit", Vault: b}); err != nil {
		t.Fatal(err)
	}
	if name, value, deleted := readRecord(t, bob, b, teamRecord); name != "SHARED_TOKEN" || value != "shared value" || deleted {
		t.Fatal("accepted grant cannot open team record")
	}
	alicePublic, _ := hybridkemtest.KeyOf(alice.keys.SharingPrivate)
	remaining := []sharingState{{Account: a.Account, Generation: a.Generation, Public: encoded(alicePublic.Public)}}
	for i := range 200 { // more than the 128 the browser once stopped at
		id := "account-" + strconv.Itoa(i)
		team.Members = append(team.Members, teamMember{AccountID: id, MembershipGeneration: 1, Role: "member", Active: true, EnvPermission: "read", GrantEpoch: 1})
		remaining = append(remaining, sharingState{Account: id, Generation: 1, Public: encoded(bobPublic.Public)})
	}
	out, err = alice.run(ctx, request{Action: "team-rotate", Vault: a, Team: &team, Owner: team.ID, Operation: "operation-rotate", Remove: []string{b.Account}, Sharing: remaining, RecordSequence: 1, Records: []recordState{teamRecord}})
	if err != nil {
		t.Fatal(err)
	}
	payload := out.(map[string]any)
	if sealed := len(payload["grant_envelopes"].([]string)); sealed != len(remaining) {
		t.Fatalf("%d sealed keys for the %d members who stay", sealed, len(remaining))
	}
	replacement := payload["records"].(recordReplacement)
	if replacement.ExpectedSequence != 1 || len(replacement.DocumentIDs) != 1 || replacement.DocumentIDs[0] != teamRecord.DocumentID || len(replacement.Envelopes) != 1 {
		t.Fatal("team rotation did not return the expected record replacement")
	}
	rotatedRaw, _ := decode(payload["scope_envelope"].(string))
	rotated, err := env.ParseVaultScope(rotatedRaw, writer.WriterPublic)
	if err != nil {
		t.Fatal(err)
	}
	if rotated.Claims.KeyEpoch != 2 {
		t.Fatal("rotation epoch not advanced")
	}
	rotatedRecordRaw, err := decode(replacement.Envelopes[0])
	if err != nil {
		t.Fatal(err)
	}
	rotatedRecord, err := env.ParseVaultRecord(rotatedRecordRaw, writer.WriterPublic)
	if err != nil {
		t.Fatal(err)
	}
	if rotatedRecord.Claims.KeyEpoch != 2 || rotatedRecord.Claims.Revision != 1 || rotatedRecord.Claims.RecordID == teamRecord.RecordID {
		t.Fatal("team rotation record fencing incorrect")
	}
	newKey, err := env.VaultRecordKey(alice.pendingKeys.Teams[0].Key, team.ID, "team", team.ID, "", 2)
	if err != nil {
		t.Fatal(err)
	}
	name, value, err := env.OpenVaultRecord(ctx, rotatedRecord, newKey)
	clear(newKey)
	if err != nil || name != "SHARED_TOKEN" || string(value) != "shared value" {
		clear(value)
		t.Fatal("team rotation did not preserve encrypted record", err)
	}
	clear(value)
	oldKey, err := env.VaultRecordKey(bob.keys.Teams[0].Key, team.ID, "team", team.ID, "", 2)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err = env.OpenVaultRecord(ctx, rotatedRecord, oldKey); err == nil {
		clear(oldKey)
		t.Fatal("removed member opened successor record ciphertext")
	}
	clear(oldKey)
}
func TestBrowserRecordIdentifierRejectsReservedNames(t *testing.T) {
	e, v := initialized(t)
	defer e.clear()
	anchor := createAnchor(t, e, v, "personal", "personal", v.Account, "")
	for _, name := range []string{"PAPERBOAT_API_AUDIT", "paperboat_token", "LD_PRELOAD", "DYLD_LIBRARY_PATH", "NODE_OPTIONS", "PYTHONPATH", "PYTHONHOME", "GOTRACEBACK", "1INVALID"} {
		_, err := e.run(context.Background(), request{Action: "records-write", Vault: v, Scope: &anchor, WorkspaceID: "personal", Kind: "personal", Owner: v.Account, Values: []dotenv.Variable{{Name: name}}})
		if err == nil {
			t.Fatalf("reserved or invalid name %q was accepted", name)
		}
	}
	if writeRecord(t, e, v, anchor, "PB_API_AUDIT", "", nil).RecordID == "" {
		t.Fatal("valid variable name has no encrypted-record identifier")
	}
}

// Everything the console saves goes through one batch: typed values, a .env file, and copies from another place.
func TestBrowserBatchWrites(t *testing.T) {
	ctx := context.Background()
	e, v := initialized(t)
	defer e.clear()
	all := createAnchor(t, e, v, "personal", "personal", v.Account, "")
	one := createAnchor(t, e, v, "personal", "personal", v.Account, "machine-one")
	first := writeBatch(t, e, v, all, request{Text: "A=one\nexport B='two words'\nPAPERBOAT_X=no\n"})
	if len(first) != 2 {
		t.Fatalf("the .env text wrote %d records", len(first))
	}
	out, err := e.run(ctx, request{Action: "dotenv", Text: "A=one\nPAPERBOAT_X=no\n"})
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := json.Marshal(out)
	if strings.Contains(string(raw), "one") || !strings.Contains(string(raw), `"names":["A"]`) || !strings.Contains(string(raw), `"line":2`) {
		t.Fatalf("dotenv must return names and skipped lines only: %s", raw)
	}
	copied := writeBatch(t, e, v, one, request{Copy: first})
	if name, value, _ := readRecord(t, e, v, copied[1]); name != "B" || value != "two words" {
		t.Fatalf("copy to one machine gave %s", name)
	}
	gone := writeBatch(t, e, v, all, request{Records: first, Deleted: true, Values: []dotenv.Variable{{Name: "A"}}})
	if len(gone) != 1 || !gone[0].Deleted || gone[0].RecordID != first[0].RecordID {
		t.Fatal("removing A did not write its tombstone")
	}
	if _, err := e.run(ctx, request{Action: "records-write", Vault: v, Scope: &all, WorkspaceID: "personal", Kind: "personal", Owner: v.Account, Records: gone, Deleted: true, Values: []dotenv.Variable{{Name: "A"}}}); err == nil {
		t.Fatal("a removed variable was removed again")
	}
	windows := request{Action: "records-write", Vault: v, Scope: &one, WorkspaceID: "personal", Kind: "personal", Owner: v.Account, Machine: "machine-one", Records: copied, WindowsNames: true, Values: []dotenv.Variable{{Name: "a"}}}
	if _, err := e.run(ctx, windows); err == nil {
		t.Fatal("Windows names that differ only by case were accepted")
	}
	windows.Values = []dotenv.Variable{{Name: "A"}}
	if _, err := e.run(ctx, windows); err != nil {
		t.Fatal(err)
	}
	// A record of another place is not taken for this one's.
	if _, err := e.run(ctx, request{Action: "records-write", Vault: v, Scope: &all, WorkspaceID: "personal", Kind: "personal", Owner: v.Account, Records: copied, Values: []dotenv.Variable{{Name: "A"}}}); err == nil {
		t.Fatal("records of another machine were accepted")
	}
}

func TestBrowserStatusPreservesSameAccountPendingPublication(t *testing.T) {
	ctx := context.Background()
	e, v := initialized(t)
	e.clear() // A total-loss reset is initiated while browser keys are locked.
	defer e.clear()
	if _, err := e.run(ctx, request{Action: "reset-vault", Vault: v, Password: "replacement password", KeyEpoch: 1}); err != nil {
		t.Fatal(err)
	}
	next := stateFrom(t, e.pendingRaw)
	status, err := e.run(ctx, request{Action: "status", Vault: vaultState{Account: v.Account}})
	if err != nil || status.(map[string]any)["unlocked"].(bool) {
		t.Fatal("locked pending reset incorrectly reports unlocked", err)
	}
	if _, err := e.run(ctx, request{Action: "commit", Vault: next}); err != nil {
		t.Fatal("same-account status erased committed reset keys", err)
	}
	if _, err := e.run(ctx, request{Action: "unlock", Vault: next, Password: "replacement password"}); err != nil {
		t.Fatal(err)
	}
	e.clear()
	if _, err := e.run(ctx, request{Action: "initialize", Vault: vaultState{Issuer: v.Issuer, Account: v.Account}, Password: "initial password"}); err != nil {
		t.Fatal(err)
	}
	next = stateFrom(t, e.pendingRaw)
	if _, err := e.run(ctx, request{Action: "status", Vault: vaultState{Account: v.Account}}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.run(ctx, request{Action: "commit", Vault: next}); err != nil {
		t.Fatal("same-account status erased initialization keys", err)
	}
	e.clear()
	if _, err := e.run(ctx, request{Action: "initialize", Vault: vaultState{Issuer: v.Issuer, Account: v.Account}, Password: "initial password"}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.run(ctx, request{Action: "status", Vault: vaultState{Account: "another-account"}}); err != nil {
		t.Fatal(err)
	}
	if e.pendingKeys != nil || e.pendingRaw != nil || len(e.raw) != 0 {
		t.Fatal("different-account status retained staged keys")
	}
}

func TestBrowserScopeConflictReconciliationVerifiesSignedHeads(t *testing.T) {
	ctx := context.Background()
	e, v := initialized(t)
	defer e.clear()
	prepare := func(previous *scopeState) scopeState {
		t.Helper()
		claims := env.VaultScopeClaims{Issuer: e.head.Issuer, OwnerKind: "personal", OwnerID: e.head.AccountID, WorkspaceID: "personal", KeyEpoch: e.keys.PersonalEpoch, Revision: 1, Previous: make([]byte, 32), WriterAccount: e.head.AccountID, WriterVaultGeneration: e.head.Generation}
		if previous != nil {
			prior, err := scopeDocument(*previous)
			if err != nil {
				t.Fatal(err)
			}
			claims = prior.Claims
			previousID, err := env.ParseDocumentID(previous.DocumentID)
			if err != nil {
				t.Fatal(err)
			}
			claims.Revision++
			claims.Previous = previousID[:]
		}
		document, err := env.SealVaultScope(ctx, claims, e.keys.PersonalKey, e.keys.WriterSeed, map[string][]byte{})
		if err != nil {
			t.Fatal(err)
		}
		metadata, err := e.run(ctx, request{Action: "scope-candidate", Vault: v, Envelope: encoded(document.Raw), WorkspaceID: "personal", Kind: "personal", Owner: v.Account})
		if err != nil {
			t.Fatal(err)
		}
		return metadata.(scopeState)
	}
	first := createAnchor(t, e, v, "personal", "personal", v.Account, "")
	candidate := prepare(&first)
	competing := prepare(&first)
	check := func(current scopeState, expected string) {
		t.Helper()
		out, err := e.run(ctx, request{Action: "scope-reconcile", Vault: v, Candidate: &candidate, Scope: &current, WorkspaceID: "personal", Kind: "personal", Owner: v.Account})
		if expected == "invalid" {
			if err == nil {
				t.Fatal("invalid signed head accepted")
			}
			return
		}
		if err != nil || out.(map[string]string)["state"] != expected {
			t.Fatal("incorrect scope reconciliation", expected, err)
		}
	}
	check(candidate, "committed")
	check(competing, "superseded")
	check(first, "retained")
	newer := prepare(&candidate)
	check(newer, "superseded")
	parsed, err := scopeDocument(candidate)
	if err != nil {
		t.Fatal(err)
	}
	claims := parsed.Claims
	claims.KeyEpoch++
	claims.Revision = 1
	claims.Previous = make([]byte, 32)
	document, err := env.SealVaultScope(ctx, claims, e.keys.PersonalKey, e.keys.WriterSeed, map[string][]byte{})
	if err != nil {
		t.Fatal(err)
	}
	epoch := candidate
	epoch.KeyEpoch = claims.KeyEpoch
	epoch.Revision = 1
	epoch.DocumentID = digest(document.ID)
	epoch.Envelope = encoded(document.Raw)
	check(epoch, "superseded")
	invalid := competing
	invalid.OwnerID = "other-account"
	check(invalid, "invalid")
	invalid = competing
	raw, _ := decode(invalid.Envelope)
	raw[len(raw)-1] ^= 1
	invalid.Envelope = encoded(raw)
	check(invalid, "invalid")
	claims.Issuer = "https://other.invalid"
	document, err = env.SealVaultScope(ctx, claims, e.keys.PersonalKey, e.keys.WriterSeed, map[string][]byte{})
	if err != nil {
		t.Fatal(err)
	}
	invalid = epoch
	invalid.DocumentID = digest(document.ID)
	invalid.Envelope = encoded(document.Raw)
	check(invalid, "invalid")
	// Scope reconciliation must never erase a staged vault/key successor.
	if _, err := e.run(ctx, request{Action: "personal-rotate", Vault: v, KeyEpoch: 1}); err != nil {
		t.Fatal(err)
	}
	pendingRaw := append([]byte(nil), e.pendingRaw...)
	defer clear(pendingRaw)
	pendingKeys := e.pendingKeys
	check(competing, "superseded")
	if !bytes.Equal(e.pendingRaw, pendingRaw) || e.pendingKeys != pendingKeys {
		t.Fatal("scope reconciliation changed staged vault/key successor")
	}
}

func TestBrowserScopeCandidateRetainsCurrentWriterAcrossCustodyAdvance(t *testing.T) {
	ctx := context.Background()
	e, initial := initialized(t)
	defer e.clear()
	prepared := createAnchor(t, e, initial, "personal", "personal", initial.Account, "")
	envelope := prepared.Envelope
	if _, err := e.run(ctx, request{Action: "password", Vault: initial, Password: "new fixture password"}); err != nil {
		t.Fatal(err)
	}
	next := stateFrom(t, e.pendingRaw)
	if _, err := e.run(ctx, request{Action: "commit", Vault: next}); err != nil {
		t.Fatal(err)
	}
	if _, err := e.run(ctx, request{Action: "scope-candidate", Vault: next, WorkspaceID: "personal", Kind: "personal", Owner: next.Account, Envelope: envelope}); err != nil {
		t.Fatal("unchanged current signer rejected after custody advance", err)
	}
	future, err := env.SealVaultScope(ctx, env.VaultScopeClaims{Issuer: e.head.Issuer, OwnerKind: "personal", OwnerID: e.head.AccountID, WorkspaceID: "personal", KeyEpoch: e.keys.PersonalEpoch, Revision: 1, Previous: make([]byte, 32), WriterAccount: e.head.AccountID, WriterVaultGeneration: e.head.Generation + 1}, e.keys.PersonalKey, e.keys.WriterSeed, map[string][]byte{})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.run(ctx, request{Action: "scope-candidate", Vault: next, WorkspaceID: "personal", Kind: "personal", Owner: next.Account, Envelope: encoded(future.Raw)}); err == nil {
		t.Fatal("future custody generation accepted")
	}
}

// A vault made natively with a recovery code recovers in the browser engine (password and code replaced in
// one version, as `pb env recover`) and the result opens natively; replaced secrets stop working and
// turning recovery off leaves no code that opens the vault.
func TestBrowserRecoveryInteroperatesWithNativeVault(t *testing.T) {
	ctx := context.Background()
	head := env.VaultHead{Issuer: "https://control.example", AccountID: "account-one", Generation: 1}
	keys, err := env.NewVaultKeys()
	if err != nil {
		t.Fatal(err)
	}
	defer keys.Clear()
	payload, _ := keys.MarshalBinary()
	oldCode, err := env.GenerateVaultRecoveryCode()
	if err != nil {
		t.Fatal(err)
	}
	protection, err := env.NewVaultProtection(ctx, head, []byte("native password"), oldCode, keys.WriterSeed)
	if err != nil {
		t.Fatal(err)
	}
	raw, _, err := env.SealProtectedVault(ctx, head, env.DocumentID{}, protection, payload)
	if err != nil {
		t.Fatal(err)
	}
	native := stateFrom(t, raw)
	opens := func(raw []byte, secret []byte, recovery bool) bool {
		h, _, _ := env.InspectPasswordVault(raw)
		open := env.OpenPasswordVault
		if recovery {
			open = env.OpenRecoveryVault
		}
		p, err := open(ctx, h, secret, raw)
		clear(p)
		return err == nil
	}

	e := &engine{}
	defer e.clear()
	if _, err := e.run(ctx, request{Action: "recover", Vault: native, Code: "pbvr1-WRONG"}); err == nil {
		t.Fatal("browser recovered with a bad code")
	}
	if _, err := e.run(ctx, request{Action: "recover", Vault: native, Code: string(oldCode)}); err != nil {
		t.Fatalf("browser did not recover a native vault: %v", err)
	}
	out, err := e.run(ctx, request{Action: "recovery-code"})
	if err != nil {
		t.Fatal(err)
	}
	fresh := out.(map[string]string)["code"]
	if _, err := e.run(ctx, request{Action: "password", Vault: native, Password: "browser password", EnableRecovery: true, Code: fresh}); err != nil {
		t.Fatal(err)
	}
	next := stateFrom(t, e.pendingRaw)
	if next.Generation != native.Generation+1 {
		t.Fatalf("recovery made generation %d, want a single successor", next.Generation)
	}
	if _, err := e.run(ctx, request{Action: "commit", Vault: next}); err != nil {
		t.Fatal(err)
	}
	if opens(e.raw, []byte("native password"), false) || opens(e.raw, oldCode, true) {
		t.Fatal("the old password or recovery code still opens the recovered vault")
	}
	if !opens(e.raw, []byte("browser password"), false) || !opens(e.raw, []byte(fresh), true) {
		t.Fatal("the new password or recovery code does not open the recovered vault natively")
	}
	if _, err := e.run(ctx, request{Action: "recovery", Vault: next}); err != nil {
		t.Fatal(err)
	}
	off := stateFrom(t, e.pendingRaw)
	if _, err := e.run(ctx, request{Action: "commit", Vault: off}); err != nil {
		t.Fatal(err)
	}
	if opens(e.raw, []byte(fresh), true) {
		t.Fatal("a recovery code opens a vault with recovery turned off")
	}
	if status, _ := e.run(ctx, request{Action: "status", Vault: off}); status.(map[string]any)["recovery_enabled"] != false {
		t.Fatal("status reports recovery on after turning it off")
	}
}

// shared/testdata/contracts/environment-e2ee-v1/cli-vault.json is a vault sealed by the CLI's own code with a recovery
// code; the console's tests recover it in the browser. It must stay a vault the native code opens.
func TestConsoleFixtureIsANativeVaultWithRecovery(t *testing.T) {
	file, err := os.ReadFile("../../../shared/testdata/contracts/environment-e2ee-v1/cli-vault.json")
	if err != nil {
		t.Fatal(err)
	}
	var fixture struct {
		Password     string     `json:"password"`
		RecoveryCode string     `json:"recovery_code"`
		Vault        vaultState `json:"vault"`
	}
	if err := json.Unmarshal(file, &fixture); err != nil {
		t.Fatal(err)
	}
	head, raw, err := fixture.Vault.verified()
	if err != nil {
		t.Fatal(err)
	}
	for _, open := range []func() ([]byte, error){
		func() ([]byte, error) {
			return env.OpenPasswordVault(context.Background(), head, []byte(fixture.Password), raw)
		},
		func() ([]byte, error) {
			return env.OpenRecoveryVault(context.Background(), head, []byte(fixture.RecoveryCode), raw)
		},
	} {
		payload, err := open()
		if err != nil {
			t.Fatal(err)
		}
		clear(payload)
	}
}

// Tombstones of removed variables are not rotated, so the number of record IDs in a scope has no cap.
func TestBrowserPersonalRotationHasNoRecordCountCap(t *testing.T) {
	ctx := context.Background()
	e, v := initialized(t)
	defer e.clear()
	anchor := createAnchor(t, e, v, "personal", "personal", v.Account, "")
	live := writeRecord(t, e, v, anchor, "TOKEN", "preserved", nil)
	live.Sequence = 1
	records := []recordState{live}
	names := make([]dotenv.Variable, 4096) // with TOKEN: 4097 record IDs, 1,001 of them live
	for i := range names {
		names[i].Name = "NAME_" + strconv.Itoa(i)
	}
	set := writeBatch(t, e, v, anchor, request{Values: names})
	for i := range set[:1000] {
		set[i].Sequence = 1
	}
	records = append(records, set[:1000]...)
	for _, tombstone := range writeBatch(t, e, v, anchor, request{Records: set, Deleted: true, Values: names[1000:]}) {
		tombstone.Sequence = 1
		records = append(records, tombstone)
	}
	if _, err := e.run(ctx, request{Action: "personal-rotate", Vault: v, KeyEpoch: 1, Inventory: []scopeState{anchor}}); err != nil {
		t.Fatal(err)
	}
	out, err := e.run(ctx, request{Action: "personal-rotate-scope", Vault: v, Scope: &anchor, RecordSequence: 1, Records: records})
	if err != nil {
		t.Fatal("rotation of a scope with 4097 record IDs refused:", err)
	}
	if replacement := out.(map[string]any)["records"].(recordReplacement); len(replacement.DocumentIDs) != 1001 || len(replacement.Envelopes) != 1001 || replacement.DocumentIDs[0] != live.DocumentID {
		t.Fatal("tombstones were carried over or a live record was lost")
	}
}
