package auth

import (
	"context"
	"encoding/json"
	"errors"
	"time"

	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// VerifiedCASet's own refusals; wire.ErrInvalidClaims and wire.ErrExpired come from the claims' Check, *Error from
// the signature.
var (
	ErrCASetWrongMachine = errors.New("managed SSH CA set is for another machine or installation")
	ErrCASetStale        = errors.New("managed SSH CA set is older than the one applied")
)

// VerifiedCASet returns the claims of a managed-SSH CA set the server signed (header typ wire.CASetType, kid in the
// JWKS) when they hold at now (wire.CASetClaims.Check: principal pb:<machine>, key cap, revoked key IDs for this
// machine, iat/exp), name this machine and installation generation, and are not older than lastVersion, the newest
// set this host applied. The host child (every platform) and the Windows service (before SYSTEM writes PaperboatSshd's
// files) both decide with it.
func VerifiedCASet(ctx context.Context, keys KeySource, token, machineID string, generation, lastVersion uint64, now time.Time) (wire.CASetClaims, error) {
	var claims wire.CASetClaims
	if len(token) > wire.MaxCASetTokenBytes {
		return wire.CASetClaims{}, wire.ErrInvalidClaims
	}
	if err := VerifySigned(ctx, keys, 0, wire.CASetType, token, wire.MaxCASetTokenBytes, &claims); err != nil {
		return wire.CASetClaims{}, err
	}
	if err := claims.Check(now); err != nil {
		return wire.CASetClaims{}, err
	}
	if machineID == "" || claims.MachineID != machineID || claims.MachineGeneration != generation {
		return wire.CASetClaims{}, ErrCASetWrongMachine
	}
	if claims.Version < lastVersion {
		return wire.CASetClaims{}, ErrCASetStale
	}
	return claims, nil
}

// CASetRecord is the newest CA set a host applied, written by whoever writes the files (the host child in the login
// user's state dir, the Windows service under root\) and only after they were written.
type CASetRecord struct {
	MachineID string `json:"machine_id"`
	Version   uint64 `json:"version"`
}

// maxCASetRecord bounds the record file.
const maxCASetRecord = 4 << 10

// ParseCASetRecord reads a record; none (nil data) is the zero record.
func ParseCASetRecord(data []byte) (CASetRecord, error) {
	var record CASetRecord
	if data == nil {
		return record, nil
	}
	if len(data) > maxCASetRecord || json.Unmarshal(data, &record) != nil || record.MachineID == "" || record.Version == 0 {
		return CASetRecord{}, errors.New("the managed SSH CA set record is damaged")
	}
	return record, nil
}

// LastVersion is the version a new set for machineID must reach: a set for another machine (re-enrolled) starts over.
func (r CASetRecord) LastVersion(machineID string) uint64 {
	if r.MachineID != machineID {
		return 0
	}
	return r.Version
}

// Next is the record after claims were applied, and whether it changed (only then is it written).
func (r CASetRecord) Next(claims wire.CASetClaims) (CASetRecord, bool) {
	next := CASetRecord{MachineID: claims.MachineID, Version: claims.Version}
	return next, next != r
}
