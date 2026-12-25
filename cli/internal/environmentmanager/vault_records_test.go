package environmentmanager

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	env "github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
)

func recordControlKey(c api.VaultLayerCoordinate) string {
	return c.WorkspaceID + "\x00" + scopeControlKey(c.OwnerKind, c.OwnerID, c.MachineID)
}
func (c *vaultScopesControl) VaultRecords(_ context.Context, coordinate api.VaultLayerCoordinate, _ uint64) (api.VaultRecordsResult, error) {
	c.recordSnapshots++
	out := c.records[recordControlKey(coordinate)]
	out.Records = append([]api.VaultRecordState{}, out.Records...)
	return out, nil
}
func (c *vaultScopesControl) GetVaultRecord(_ context.Context, coordinate api.VaultLayerCoordinate, id string) (api.VaultRecordState, error) {
	c.recordGets++
	for _, record := range c.records[recordControlKey(coordinate)].Records {
		if record.RecordID == id {
			return record, nil
		}
	}
	return api.VaultRecordState{}, &api.APIError{Status: 404}
}
func (c *vaultScopesControl) PutVaultRecords(_ context.Context, coordinate api.VaultLayerCoordinate, in api.VaultRecordsPut) (api.VaultRecordsWritten, error) {
	local, err := c.store.LoadPasswordVault(c.issuer, c.account)
	if err != nil {
		return api.VaultRecordsWritten{}, err
	}
	defer local.Clear()
	var staged api.VaultRecordsPut
	if local.Operation == nil || local.Operation.Kind != "records-put" || local.Operation.WorkspaceID != coordinate.WorkspaceID || local.Operation.OwnerKind != coordinate.OwnerKind || local.Operation.OwnerID != coordinate.OwnerID || local.Operation.MachineID != coordinate.MachineID || json.Unmarshal(local.Operation.Request, &staged) != nil || !reflect.DeepEqual(staged, in) || bytes.Contains(local.Operation.Request, c.canary) && len(c.canary) > 0 {
		return api.VaultRecordsWritten{}, errors.New("record operation not exactly encrypted and journaled")
	}
	c.recordPuts = append(c.recordPuts, in)
	if c.recordFailure == "conflict" {
		return api.VaultRecordsWritten{}, &api.APIError{Status: 409, Code: "version_conflict"}
	}
	if c.recordFailure == "full" {
		return api.VaultRecordsWritten{}, &api.APIError{Status: 409, Code: "record_capacity_exceeded"}
	}
	if c.recordFailure == "denied" {
		return api.VaultRecordsWritten{}, &api.APIError{Status: 403, Code: "forbidden"}
	}
	if previous, ok := c.recordOperations[in.OperationID]; ok {
		if !reflect.DeepEqual(c.recordOperationRequests[in.OperationID], in) {
			return api.VaultRecordsWritten{}, errors.New("changed record replay")
		}
		return previous, nil
	}
	key := recordControlKey(coordinate)
	current := c.records[key]
	next := api.VaultRecordsResult{Sequence: current.Sequence + 1, Records: append([]api.VaultRecordState{}, current.Records...)}
	out := api.VaultRecordsWritten{Sequence: next.Sequence}
	for _, mutation := range in.Records {
		state, err := rotationRecordState(mutation.Envelope, c.writerPublic, next.Sequence)
		if err != nil {
			return out, err
		}
		if state.WorkspaceID != coordinate.WorkspaceID || state.OwnerKind != coordinate.OwnerKind || state.OwnerID != coordinate.OwnerID || state.MachineID != coordinate.MachineID || state.Revision != mutation.ExpectedRevision+1 {
			return out, errors.New("wrong signed record coordinate or revision")
		}
		index := -1
		for i, old := range next.Records {
			if old.RecordID == state.RecordID {
				index = i
				if old.Revision != mutation.ExpectedRevision {
					return out, &api.APIError{Status: 409, Code: "version_conflict"}
				}
			}
		}
		if index < 0 && mutation.ExpectedRevision != 0 {
			return out, &api.APIError{Status: 409, Code: "version_conflict"}
		}
		if index < 0 {
			next.Records = append(next.Records, state)
		} else {
			next.Records[index] = state
		}
	}
	if c.records == nil {
		c.records = map[string]api.VaultRecordsResult{}
	}
	if c.recordOperations == nil {
		c.recordOperations = map[string]api.VaultRecordsWritten{}
		c.recordOperationRequests = map[string]api.VaultRecordsPut{}
	}
	c.records[key] = next
	c.recordOperations[in.OperationID] = out
	c.recordOperationRequests[in.OperationID] = in
	c.events = append(c.events, "records")
	if c.recordFailure == "lost" {
		c.recordFailure = ""
		return api.VaultRecordsWritten{}, errors.New("lost record acknowledgement")
	}
	return out, nil
}

func TestSingleRecordMutationSkipsSnapshotAndResumesExactCiphertext(t *testing.T) {
	ctx := context.Background()
	v, c, store := newVaultScopesFixture(t)
	c.recordFailure = "lost"
	if err := v.SetScopeVariable(ctx, "personal", v.AccountID, "", "VALUE", []byte("first")); err == nil {
		t.Fatal("lost ACK hidden")
	}
	local, err := store.LoadPasswordVault(v.Issuer, v.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	if local.Operation == nil || local.Operation.Kind != "records-put" {
		local.Clear()
		t.Fatal("lost ACK journal absent")
	}
	request := bytes.Clone(local.Operation.Request)
	local.Clear()
	if err := v.Resume(ctx); err != nil {
		t.Fatal(err)
	}
	if c.recordSnapshots != 0 || c.recordGets != 0 || len(c.recordPuts) != 2 || !reflect.DeepEqual(c.recordPuts[0], c.recordPuts[1]) {
		t.Fatal("single setter fetched snapshot or changed retry")
	}
	encoded, _ := json.Marshal(c.recordPuts[1])
	if !bytes.Equal(encoded, request) {
		t.Fatal("saved ciphertext not replayed exactly")
	}
	anchor := c.scopes[scopeControlKey("personal", v.AccountID, "")]
	priorPuts := len(c.scopePuts)
	c.recordFailure = "conflict"
	err = v.SetScopeVariable(ctx, "personal", v.AccountID, "", "VALUE", []byte("competing"))
	var conflict *ScopeRefreshConflict
	if !errors.As(err, &conflict) {
		t.Fatal("record conflict not actionable", err)
	}
	local, err = store.LoadPasswordVault(v.Issuer, v.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Clear()
	if local.Operation != nil || len(c.scopePuts) != priorPuts || c.scopes[scopeControlKey("personal", v.AccountID, "")].DocumentID != anchor.DocumentID || c.recordSnapshots != 0 {
		t.Fatal("record conflict altered anchor or retained rejected operation")
	}
	keys, err := env.ParseVaultKeys(local.Payload)
	if err != nil {
		t.Fatal(err)
	}
	defer keys.Clear()
	scope, err := api.DecodeVaultScope(anchor)
	if err != nil {
		t.Fatal(err)
	}
	key, err := v.recordKey(&keys, scope)
	if err != nil {
		t.Fatal(err)
	}
	defer clear(key)
	state := c.records[recordControlKey(recordCoordinate(scope))].Records[0]
	parsed, err := state.Decode()
	if err != nil {
		t.Fatal(err)
	}
	_, value, err := env.OpenVaultRecord(ctx, parsed, key)
	if err != nil || string(value) != "first" {
		clear(value)
		t.Fatal("rejected CAS overwrote committed value", err)
	}
	clear(value)
}

func TestDeniedRecordWriteIsReportedAndNotLeftPending(t *testing.T) {
	ctx := context.Background()
	v, c, store := newVaultScopesFixture(t)
	c.recordFailure = "denied"
	err := v.SetScopeVariable(ctx, "personal", v.AccountID, "", "VALUE", []byte("first"))
	var rejected *api.APIError
	var pending *ScopePublicationPending
	if !errors.As(err, &rejected) || rejected.Status != 403 || errors.As(err, &pending) {
		t.Fatalf("denied write err=%v, want definitive 403 and not pending", err)
	}
	local, err := store.LoadPasswordVault(v.Issuer, v.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Clear()
	if local.Operation != nil {
		t.Fatal("denied write left a staged operation")
	}
	c.recordFailure = ""
	if err := v.SetScopeVariable(ctx, "personal", v.AccountID, "", "VALUE", []byte("second")); err != nil {
		t.Fatalf("next edit after denial: %v", err)
	}
}

// F21-170: the server refuses the byte after 256 KiB with 409 record_capacity_exceeded; that is
// a definite refusal, so the staged write is dropped and the next edit is not blocked behind `pb env resume`.
func TestScopeLimitRefusalIsReportedAndNotLeftPending(t *testing.T) {
	ctx := context.Background()
	v, c, store := newVaultScopesFixture(t)
	c.recordFailure = "full"
	err := v.SetScopeVariable(ctx, "personal", v.AccountID, "", "VALUE", []byte("first"))
	var rejected *api.APIError
	var pending *ScopePublicationPending
	if !errors.As(err, &rejected) || rejected.Code != "record_capacity_exceeded" || errors.As(err, &pending) {
		t.Fatalf("full scope err=%v, want the definite 409 and not pending", err)
	}
	local, err := store.LoadPasswordVault(v.Issuer, v.AccountID)
	if err != nil {
		t.Fatal(err)
	}
	defer local.Clear()
	if local.Operation != nil {
		t.Fatal("a refused write left a staged operation")
	}
	c.recordFailure = ""
	if err := v.SetScopeVariable(ctx, "personal", v.AccountID, "", "VALUE", []byte("second")); err != nil {
		t.Fatalf("next edit after the refusal: %v", err)
	}
}

// Windows treats Path and PATH as one variable, so a scope delivered to a Windows
// machine must not hold both; any other machine keeps names case-sensitive.
func TestWindowsScopeRefusesNamesDifferingOnlyByCase(t *testing.T) {
	ctx := context.Background()
	v, c, _ := newVaultScopesFixture(t)
	if err := v.SetScopeVariable(ctx, "personal", v.AccountID, "", "Path", []byte("one")); err != nil {
		t.Fatal(err)
	}
	v.WindowsNames = func(context.Context) (bool, error) { return true, nil }
	puts := len(c.recordPuts)
	err := v.SetScopeVariable(ctx, "personal", v.AccountID, "", "PATH", []byte("two"))
	var conflict *NameCaseConflict
	if !errors.As(err, &conflict) || conflict.Name != "PATH" || conflict.Existing != "Path" {
		t.Fatalf("case collision accepted on a Windows scope: %v", err)
	}
	if len(c.recordPuts) != puts {
		t.Fatal("refused name was still written")
	}
	if err := v.SetScopeVariable(ctx, "personal", v.AccountID, "", "Path", []byte("again")); err != nil {
		t.Fatalf("updating the same name must stay allowed: %v", err)
	}
	if err := v.SetScopeVariable(ctx, "personal", v.AccountID, "", "OTHER", []byte("x")); err != nil {
		t.Fatalf("unrelated name refused: %v", err)
	}
	v.WindowsNames = nil
	if err := v.SetScopeVariable(ctx, "personal", v.AccountID, "", "PATH", []byte("unix")); err != nil {
		t.Fatalf("Unix scopes stay case-sensitive: %v", err)
	}
}

// F21-170: the number of variables in one place has no limit; 1,000 are written at once, changed, listed and given a
// new key (a team's and one's own), and only the size refuses a write, before anything is sent.
func TestThousandVariablesAreWrittenChangedListedAndRotated(t *testing.T) {
	ctx := context.Background()
	v, base, store := newVaultScopesFixture(t)
	control := &teamRecordRotationControl{personalRotationControl: &personalRotationControl{vaultScopesControl: base, stages: map[string]api.VaultPersonalScopeStage{}, epoch: 1, records: map[string]api.VaultRecordsResult{}}}
	v.Client = control
	const team = "team_alpha"
	if err := v.CreateTeamAt(ctx, team, 1, 1); err != nil {
		t.Fatal(err)
	}
	variables := func(value string) map[string][]byte {
		values := make(map[string][]byte, 1000)
		for i := range 1000 {
			values[fmt.Sprintf("VAR_%03d", i)] = fmt.Appendf(nil, "%s %d", value, i)
		}
		return values
	}
	places := []struct{ kind, owner string }{{"team", team}, {"personal", v.AccountID}}
	for _, place := range places {
		for _, value := range []string{"first", "second"} {
			if err := v.SetScopeVariables(ctx, place.kind, place.owner, "", variables(value)); err != nil {
				t.Fatalf("%s: writing 1,000 variables: %v", place.kind, err)
			}
		}
		if base.recordGets != 0 {
			t.Fatal("changing 1,000 variables asked for them one by one")
		}
		full := map[string][]byte{}
		for i := range 8 {
			full[fmt.Sprintf("BIG_%d", i)] = bytes.Repeat([]byte("v"), env.MaximumValueBytes)
		}
		var refused *api.APIError
		if err := v.SetScopeVariables(ctx, place.kind, place.owner, "", full); !errors.As(err, &refused) || refused.Code != "record_capacity_exceeded" {
			t.Fatalf("%s: more than 256 KiB: %v", place.kind, err)
		}
	}
	if err := v.RotateTeam(ctx, team, nil, false); err != nil {
		t.Fatal("rotating the team's key:", err)
	}
	if err := v.RotatePersonal(ctx); err != nil {
		t.Fatal("rotating one's own key:", err)
	}
	local, keys := loadVaultKeysForScopeTest(t, store)
	defer local.Clear()
	defer keys.Clear()
	for _, place := range places {
		scope, err := api.DecodeVaultScope(base.scopes[scopeControlKey(place.kind, place.owner, "")])
		if err != nil {
			t.Fatal(err)
		}
		values, _, err := v.readScopeRecords(ctx, &keys, scope)
		if err != nil || scope.Claims.KeyEpoch != 2 || !reflect.DeepEqual(values, variables("second")) {
			t.Fatalf("%s: %d variables under key %d after the rotation, err %v", place.kind, len(values), scope.Claims.KeyEpoch, err)
		}
		clearVaultValues(values)
	}
}
