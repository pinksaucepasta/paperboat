package environmentmanager

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	env "github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"
)

type VaultRecordClient interface {
	GetVaultRecord(context.Context, api.VaultLayerCoordinate, string) (api.VaultRecordState, error)
	PutVaultRecords(context.Context, api.VaultLayerCoordinate, api.VaultRecordsPut) (api.VaultRecordsWritten, error)
	VaultRecords(context.Context, api.VaultLayerCoordinate, uint64) (api.VaultRecordsResult, error)
}

func recordCoordinate(scope env.VaultScope) api.VaultLayerCoordinate {
	c := scope.Claims
	return api.VaultLayerCoordinate{WorkspaceID: c.WorkspaceID, OwnerKind: c.OwnerKind, OwnerID: c.OwnerID, MachineID: c.MachineID}
}
func (v PasswordVault) recordKey(keys *env.VaultKeys, scope env.VaultScope) ([]byte, error) {
	c := scope.Claims
	root, epoch, err := scopeKey(keys, c.OwnerKind, c.OwnerID, v.AccountID)
	if err != nil {
		return nil, err
	}
	if c.Issuer != v.Issuer || c.KeyEpoch != epoch {
		return nil, ErrIntegrity
	}
	return env.VaultRecordKey(root, c.WorkspaceID, c.OwnerKind, c.OwnerID, c.MachineID, c.KeyEpoch)
}

func (v PasswordVault) readScopeRecords(ctx context.Context, keys *env.VaultKeys, scope env.VaultScope) (map[string][]byte, []api.VaultRecordState, error) {
	c, ok := v.Client.(VaultRecordClient)
	if !ok {
		return nil, nil, env.ErrInvalid
	}
	key, err := v.recordKey(keys, scope)
	if err != nil {
		return nil, nil, err
	}
	defer clear(key)
	result, err := c.VaultRecords(ctx, recordCoordinate(scope), 0)
	if err != nil {
		return nil, nil, err
	}
	values := map[string][]byte{}
	success := false
	defer func() {
		if !success {
			clearVaultValues(values)
		}
	}()
	for _, state := range result.Records {
		if state.KeyEpoch != scope.Claims.KeyEpoch || state.WorkspaceID != scope.Claims.WorkspaceID || state.OwnerKind != scope.Claims.OwnerKind || state.OwnerID != scope.Claims.OwnerID || state.MachineID != scope.Claims.MachineID {
			return nil, nil, ErrIntegrity
		}
		record, err := state.Decode()
		if err != nil || record.Claims.Issuer != v.Issuer {
			return nil, nil, ErrIntegrity
		}
		name, value, err := env.OpenVaultRecord(ctx, record, key)
		if err != nil {
			return nil, nil, err
		}
		if record.Claims.Deleted {
			clear(value)
			continue
		}
		if _, exists := values[name]; exists {
			clear(value)
			return nil, nil, ErrIntegrity
		}
		values[name] = value
	}
	success = true
	return values, result.Records, nil
}

// ensureRecordAnchor checks the scope the server answered (state, err), or creates it when the server has none.
func (v PasswordVault) ensureRecordAnchor(ctx context.Context, local *config.PasswordVaultRecord, keys *env.VaultKeys, state api.VaultScopeState, err error, kind, owner, machine string) (env.VaultScope, error) {
	if err == nil {
		scope, err := api.DecodeVaultScope(state)
		if err != nil {
			return env.VaultScope{}, ErrIntegrity
		}
		key, err := v.recordKey(keys, scope)
		clear(key)
		if err != nil || scope.Claims.WorkspaceID != v.scopeWorkspace(kind, owner) || scope.Claims.OwnerKind != kind || scope.Claims.OwnerID != owner || scope.Claims.MachineID != machine {
			return env.VaultScope{}, ErrIntegrity
		}
		root, _, err := scopeKey(keys, kind, owner, v.AccountID)
		if err != nil {
			return env.VaultScope{}, err
		}
		values, err := env.OpenVaultScope(ctx, scope, root)
		defer clearVaultValues(values)
		if err != nil || len(values) != 0 {
			return env.VaultScope{}, ErrIntegrity
		}
		return scope, nil
	}
	if !vaultAPIResourceAbsentOnly(err) {
		return env.VaultScope{}, err
	}
	root, epoch, err := scopeKey(keys, kind, owner, v.AccountID)
	if err != nil {
		return env.VaultScope{}, err
	}
	scope, err := env.SealVaultScope(ctx, env.VaultScopeClaims{Issuer: v.Issuer, WorkspaceID: v.scopeWorkspace(kind, owner), OwnerKind: kind, OwnerID: owner, MachineID: machine, KeyEpoch: epoch, Revision: 1, Previous: make([]byte, 32), WriterAccount: v.AccountID, WriterVaultGeneration: local.Head.Generation}, root, keys.WriterSeed, map[string][]byte{})
	if err != nil {
		return env.VaultScope{}, err
	}
	op, err := newVaultOperationID()
	if err != nil {
		return env.VaultScope{}, err
	}
	if err := v.stageOperation(ctx, local, "scope-put", kind, owner, machine, api.VaultScopePut{OperationID: op, Envelope: vaultEncoded(scope.Raw)}); err != nil {
		return env.VaultScope{}, err
	}
	return scope, nil
}

func (v PasswordVault) SetScopeVariable(ctx context.Context, kind, owner, machine, name string, value []byte) error {
	return v.SetScopeVariables(ctx, kind, owner, machine, map[string][]byte{name: value})
}

// SetScopeVariables sets every name in one write: all of them or none.
func (v PasswordVault) SetScopeVariables(ctx context.Context, kind, owner, machine string, values map[string][]byte) error {
	_, _, err := v.changeScopeRecords(ctx, kind, owner, machine, values, false, false)
	return err
}
func (v PasswordVault) RemoveScopeVariable(ctx context.Context, kind, owner, machine, name string) error {
	_, _, err := v.changeScopeRecords(ctx, kind, owner, machine, map[string][]byte{name: nil}, true, false)
	return err
}

// ChangeAndDeliver sets the names (or, deleted, removes them) and gives the scope's key to every machine that still
// lacks it, as SetScopeVariables and RefreshSource do, reading the vault and the scope once for both. saved says the
// change itself is committed, whatever the error; delivered counts the machines given the key.
func (v PasswordVault) ChangeAndDeliver(ctx context.Context, kind, owner, machine string, values map[string][]byte, deleted bool) (saved bool, delivered int, err error) {
	return v.changeScopeRecords(ctx, kind, owner, machine, values, deleted, true)
}

func (v PasswordVault) changeScopeRecords(ctx context.Context, kind, owner, machine string, values map[string][]byte, deleted, deliver bool) (saved bool, delivered int, err error) {
	if len(values) == 0 {
		return false, 0, env.ErrInvalid
	}
	var state api.VaultScopeState
	var stateErr, windowsErr error
	windows := false
	err = v.withVaultKeysBeside(ctx, func(c VaultDataClient) {
		reads := []func(){func() {
			state, stateErr = readScopedVaultSource(ctx, c, v.scopeWorkspace(kind, owner), kind, owner, machine)
		}}
		if v.WindowsNames != nil && !deleted {
			reads = append(reads, func() { windows, windowsErr = v.WindowsNames(ctx) })
		}
		together(reads)
	}, func(local *config.PasswordVaultRecord, keys *env.VaultKeys, c VaultDataClient) error {
		records, ok := v.Client.(VaultRecordClient)
		if !ok {
			return env.ErrInvalid
		}
		// Before anything is written: a place holds no more, whatever it has now.
		size := 0
		for name, value := range values {
			size += len(name) + len(value) + env.MaximumScopeBytes/vaultprotocol.MaximumScopeRecords // encrypted, each is that much longer
		}
		if size > env.MaximumScopeBytes {
			return &api.APIError{Status: 409, Code: "record_capacity_exceeded"}
		}
		if windowsErr != nil {
			return windowsErr
		}
		anchor, err := v.ensureRecordAnchor(ctx, local, keys, state, stateErr, kind, owner, machine)
		if err != nil {
			return err
		}
		key, err := v.recordKey(keys, anchor)
		if err != nil {
			return err
		}
		defer clear(key)
		names := make([]string, 0, len(values))
		for name := range values {
			names = append(names, name)
		}
		sort.Strings(names)
		// One name's record is asked for by itself, several are found in one read of the place.
		current := func(id string) (api.VaultRecordState, error) {
			return records.GetVaultRecord(ctx, recordCoordinate(anchor), id)
		}
		if stateErr != nil {
			current = recordAmong(nil) // created just now: the server refuses a first revision of a name that does exist
		} else if len(names) > 1 {
			held, err := records.VaultRecords(ctx, recordCoordinate(anchor), 0)
			if err != nil {
				return err
			}
			current = recordAmong(held.Records)
		}
		mutations := make([]api.VaultRecordMutation, len(names))
		failures := make([]error, len(names)+1)
		reads := make([]func(), 0, len(names)+2)
		if windows {
			reads = append(reads, func() { failures[0] = v.refuseWindowsNameCollision(ctx, keys, anchor, names) })
		}
		for i, name := range names {
			reads = append(reads, func() {
				mutations[i], failures[i+1] = v.sealRecordMutation(ctx, local, keys, current, anchor, key, name, values[name], deleted)
			})
		}
		var recipients sourceRecipients
		if deliver {
			reads = append(reads, func() { recipients = v.readSourceRecipients(ctx, c, kind, owner, machine) })
		}
		together(reads)
		for _, err := range failures {
			if err != nil {
				return err
			}
		}
		op, err := newVaultOperationID()
		if err != nil {
			return err
		}
		if err := v.stageOperation(ctx, local, "records-put", kind, owner, machine, api.VaultRecordsPut{OperationID: op, Records: mutations}); err != nil {
			return err
		}
		saved = true
		if !deliver {
			return nil
		}
		delivered, err = v.deliverSource(ctx, local, keys, anchor, recipients)
		return err
	})
	return saved, delivered, err
}

func recordAmong(records []api.VaultRecordState) func(string) (api.VaultRecordState, error) {
	byID := make(map[string]api.VaultRecordState, len(records))
	for _, record := range records {
		byID[record.RecordID] = record
	}
	return func(id string) (api.VaultRecordState, error) {
		record, ok := byID[id]
		if !ok {
			return record, &api.APIError{Status: 404}
		}
		return record, nil
	}
}

// sealRecordMutation seals one name's next revision against the server's current one.
func (v PasswordVault) sealRecordMutation(ctx context.Context, local *config.PasswordVaultRecord, keys *env.VaultKeys, current func(string) (api.VaultRecordState, error), anchor env.VaultScope, key []byte, name string, value []byte, deleted bool) (api.VaultRecordMutation, error) {
	id, err := env.VaultRecordIdentifier(key, name)
	if err != nil {
		return api.VaultRecordMutation{}, err
	}
	coordinate := recordCoordinate(anchor)
	previous, err := current(id)
	if !vaultAPIResourceAbsentOnly(err) && err != nil {
		return api.VaultRecordMutation{}, err
	}
	var revision uint64
	if err == nil {
		old, err := previous.Decode()
		if err != nil || old.Claims.Issuer != v.Issuer || old.Claims.KeyEpoch != anchor.Claims.KeyEpoch || old.Claims.RecordID != id || old.Claims.WorkspaceID != coordinate.WorkspaceID || old.Claims.OwnerKind != coordinate.OwnerKind || old.Claims.OwnerID != coordinate.OwnerID || old.Claims.MachineID != coordinate.MachineID {
			return api.VaultRecordMutation{}, ErrIntegrity
		}
		revision = old.Claims.Revision
		if deleted && old.Claims.Deleted {
			return api.VaultRecordMutation{}, ErrVariableNotConfigured
		}
	} else if deleted {
		return api.VaultRecordMutation{}, ErrVariableNotConfigured
	}
	claims := env.VaultRecordClaims{Issuer: v.Issuer, WorkspaceID: coordinate.WorkspaceID, OwnerKind: coordinate.OwnerKind, OwnerID: coordinate.OwnerID, MachineID: coordinate.MachineID, KeyEpoch: anchor.Claims.KeyEpoch, RecordID: id, Revision: revision + 1, Deleted: deleted, WriterAccount: v.AccountID, WriterVaultGeneration: local.Head.Generation}
	record, err := env.SealVaultRecord(ctx, claims, key, keys.WriterSeed, name, value)
	if err != nil {
		return api.VaultRecordMutation{}, err
	}
	return api.VaultRecordMutation{ExpectedRevision: revision, Envelope: vaultEncoded(record.Raw)}, nil
}

func (v PasswordVault) publishRecordsOperation(ctx context.Context, local *config.PasswordVaultRecord) error {
	c, ok := v.Client.(VaultRecordClient)
	if !ok {
		return env.ErrInvalid
	}
	op := local.Operation
	var in api.VaultRecordsPut
	if op == nil || json.Unmarshal(op.Request, &in) != nil || len(in.Records) == 0 {
		return ErrIntegrity
	}
	coordinate := api.VaultLayerCoordinate{WorkspaceID: op.WorkspaceID, OwnerKind: op.OwnerKind, OwnerID: op.OwnerID, MachineID: op.MachineID}
	out, err := c.PutVaultRecords(ctx, coordinate, in)
	if err != nil {
		var rejected *api.APIError
		if errors.As(err, &rejected) && rejected.Status == 409 && rejected.Code == "version_conflict" {
			local.Operation = nil
			if saveErr := v.Store.SavePasswordVault(*local); saveErr != nil {
				return errors.Join(err, saveErr)
			}
			return &ScopeRefreshConflict{Cause: err}
		}
		if vaultWriteDenied(err) || vaultLimitRefused(err) {
			return v.dropDeniedOperation(local, err)
		}
		return &ScopePublicationPending{Cause: err}
	}
	if out.Sequence == 0 {
		return ErrIntegrity
	}
	return nil
}

// refuseWindowsNameCollision refuses names when one differs only by case from
// another of them or from a name the scope already has. Setting an existing
// name again is a normal update.
func (v PasswordVault) refuseWindowsNameCollision(ctx context.Context, keys *env.VaultKeys, anchor env.VaultScope, names []string) error {
	values, _, err := v.readScopeRecords(ctx, keys, anchor)
	if err != nil {
		return err
	}
	defer clearVaultValues(values)
	byFold := make(map[string]string, len(values)+len(names))
	for existing := range values {
		byFold[strings.ToUpper(existing)] = existing
	}
	for _, name := range names {
		fold := strings.ToUpper(name)
		if existing, ok := byFold[fold]; ok && existing != name {
			return &NameCaseConflict{Name: name, Existing: existing}
		}
		byFold[fold] = name
	}
	return nil
}
