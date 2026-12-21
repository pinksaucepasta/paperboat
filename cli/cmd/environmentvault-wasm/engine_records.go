package main

import (
	"context"
	"errors"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/dotenv"
	env "github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
)

type recordState struct {
	WorkspaceID  string `json:"workspace_id"`
	Kind         string `json:"owner_kind"`
	Owner        string `json:"owner_id"`
	Machine      string `json:"machine_id"`
	Epoch        uint64 `json:"key_epoch"`
	RecordID     string `json:"record_id"`
	Revision     uint64 `json:"revision"`
	Deleted      bool   `json:"deleted"`
	Sequence     uint64 `json:"sequence"`
	DocumentID   string `json:"document_id"`
	WriterPublic string `json:"writer_public"`
	Envelope     string `json:"envelope"`
}

func recordDocument(s recordState) (env.VaultRecord, error) {
	raw, err := decode(s.Envelope)
	if err != nil {
		return env.VaultRecord{}, err
	}
	writer, err := decode(s.WriterPublic)
	if err != nil {
		return env.VaultRecord{}, err
	}
	record, err := env.ParseVaultRecord(raw, writer)
	if err != nil {
		return env.VaultRecord{}, err
	}
	c := record.Claims
	if digest(record.ID) != s.DocumentID || c.WorkspaceID != s.WorkspaceID || c.OwnerKind != s.Kind || c.OwnerID != s.Owner || c.MachineID != s.Machine || c.KeyEpoch != s.Epoch || c.RecordID != s.RecordID || c.Revision != s.Revision || c.Deleted != s.Deleted {
		return env.VaultRecord{}, env.ErrInvalid
	}
	return record, nil
}

func (e *engine) recordRoot(kind, owner string) ([]byte, uint64, error) {
	if kind == "personal" && owner == e.head.AccountID {
		return e.keys.PersonalKey, e.keys.PersonalEpoch, nil
	}
	if kind == "team" {
		for _, key := range e.keys.Teams {
			if key.TeamID == owner {
				return key.Key, key.Epoch, nil
			}
		}
		return nil, 0, errors.New("You don’t have this team’s current key. Ask an owner or admin for it.")
	}
	return nil, 0, env.ErrInvalid
}

// recordKey is the key of one place's records, and the epoch it belongs to.
func (e *engine) recordKey(workspace, kind, owner, machine string) ([]byte, uint64, error) {
	root, epoch, err := e.recordRoot(kind, owner)
	if err != nil {
		return nil, 0, err
	}
	key, err := env.VaultRecordKey(root, workspace, kind, owner, machine, epoch)
	return key, epoch, err
}

// openRecord decrypts one record; the caller clears the value, which never leaves the engine.
func (e *engine) openRecord(ctx context.Context, s recordState) (string, []byte, error) {
	key, epoch, err := e.recordKey(s.WorkspaceID, s.Kind, s.Owner, s.Machine)
	if err != nil {
		return "", nil, err
	}
	defer clear(key)
	record, err := recordDocument(s)
	if err != nil || record.Claims.Issuer != e.head.Issuer || s.Epoch != epoch {
		return "", nil, env.ErrInvalid
	}
	return env.OpenVaultRecord(ctx, record, key)
}

type recordName struct {
	Name    string `json:"name"`
	Deleted bool   `json:"deleted"`
}

// recordNames opens every record and returns their names in the same order, never a value. A team's records come
// back without a name while this vault does not hold the team's current key.
func (e *engine) recordNames(ctx context.Context, r request) (any, error) {
	if err := e.current(r.Vault); err != nil {
		return nil, err
	}
	names := make([]recordName, len(r.Records))
	for i, record := range r.Records {
		if record.Kind == "team" {
			if _, epoch, err := e.recordRoot(record.Kind, record.Owner); err != nil || epoch != record.Epoch {
				continue
			}
		}
		name, value, err := e.openRecord(ctx, record)
		clear(value)
		if err != nil {
			return nil, err
		}
		names[i] = recordName{Name: name, Deleted: record.Deleted}
	}
	return map[string]any{"names": names}, nil
}

func (e *engine) createScope(ctx context.Context, r request) (any, error) {
	if err := e.current(r.Vault); err != nil {
		return nil, err
	}
	root, epoch, err := e.recordRoot(r.Kind, r.Owner)
	if err != nil {
		return nil, err
	}
	if r.Scope != nil {
		return nil, env.ErrInvalid
	}
	anchor, err := env.SealVaultScope(ctx, env.VaultScopeClaims{Issuer: e.head.Issuer, WorkspaceID: r.WorkspaceID, OwnerKind: r.Kind, OwnerID: r.Owner, MachineID: r.Machine, KeyEpoch: epoch, Revision: 1, Previous: make([]byte, 32), WriterAccount: e.head.AccountID, WriterVaultGeneration: e.head.Generation}, root, e.keys.WriterSeed, map[string][]byte{})
	if err != nil {
		return nil, err
	}
	return map[string]string{"envelope": encoded(anchor.Raw)}, nil
}

// writeRecords seals the next revision of every variable in the request for one place. `records` are the place's
// records now, deleted ones too: a name keeps its record.
func (e *engine) writeRecords(ctx context.Context, r request) (any, error) {
	if err := e.current(r.Vault); err != nil {
		return nil, err
	}
	key, epoch, err := e.recordKey(r.WorkspaceID, r.Kind, r.Owner, r.Machine)
	if err != nil {
		return nil, err
	}
	defer clear(key)
	if r.Scope == nil {
		return nil, env.ErrInvalid
	}
	anchor, err := scopeDocument(*r.Scope)
	if err != nil {
		return nil, err
	}
	c := anchor.Claims
	if c.Issuer != e.head.Issuer || c.WorkspaceID != r.WorkspaceID || c.OwnerKind != r.Kind || c.OwnerID != r.Owner || c.MachineID != r.Machine || c.KeyEpoch != epoch {
		return nil, env.ErrInvalid
	}
	variables, err := e.requestValues(ctx, r)
	if err != nil {
		return nil, err
	}
	current := make(map[string]recordState, len(r.Records))
	for _, record := range r.Records {
		if record.WorkspaceID != r.WorkspaceID || record.Kind != r.Kind || record.Owner != r.Owner || record.Machine != r.Machine || record.Epoch != epoch {
			return nil, env.ErrInvalid
		}
		current[record.RecordID] = record
	}
	if r.WindowsNames && !r.Deleted {
		if err := e.refuseWindowsCollision(ctx, r.Records, variables); err != nil {
			return nil, err
		}
	}
	type mutation struct {
		Expected uint64 `json:"expected_revision"`
		Envelope string `json:"envelope"`
	}
	mutations := make([]mutation, 0, len(variables))
	for _, variable := range variables {
		id, err := env.VaultRecordIdentifier(key, variable.Name)
		if err != nil {
			return nil, err
		}
		old, exists := current[id]
		if r.Deleted && (!exists || old.Deleted) {
			return nil, errors.New(variable.Name + " is not set there.")
		}
		if exists {
			if document, err := recordDocument(old); err != nil || document.Claims.Issuer != e.head.Issuer {
				return nil, env.ErrInvalid
			}
		}
		value := []byte(variable.Value)
		record, err := env.SealVaultRecord(ctx, env.VaultRecordClaims{Issuer: e.head.Issuer, WorkspaceID: r.WorkspaceID, OwnerKind: r.Kind, OwnerID: r.Owner, MachineID: r.Machine, KeyEpoch: epoch, RecordID: id, Revision: old.Revision + 1, Deleted: r.Deleted, WriterAccount: e.head.AccountID, WriterVaultGeneration: e.head.Generation}, key, e.keys.WriterSeed, variable.Name, value)
		clear(value)
		if err != nil {
			return nil, err
		}
		mutations = append(mutations, mutation{old.Revision, encoded(record.Raw)})
	}
	return map[string]any{"records": mutations, "names": variableNames(variables)}, nil
}

func (e *engine) refuseWindowsCollision(ctx context.Context, records []recordState, variables []dotenv.Variable) error {
	byFold := map[string]string{}
	for _, record := range records {
		if record.Deleted {
			continue
		}
		name, value, err := e.openRecord(ctx, record)
		clear(value)
		if err != nil {
			return err
		}
		byFold[strings.ToUpper(name)] = name
	}
	for _, variable := range variables {
		fold := strings.ToUpper(variable.Name)
		if existing, ok := byFold[fold]; ok && existing != variable.Name {
			return errors.New("Windows treats " + variable.Name + " and " + existing + " as the same variable, so both cannot be set for the same machines.")
		}
		byFold[fold] = variable.Name
	}
	return nil
}
