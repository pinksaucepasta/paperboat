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
// machine, iat/exp) and fit pin: its machine, an installation generation no lower than the pinned one and a version
// no older than the newest applied. Without a pinned machine nothing is accepted. The host child (every platform, pin =
// its registration) and the Windows service (pin = what an administrator bound) both decide with it.
func VerifiedCASet(ctx context.Context, keys KeySource, token string, pin CASetRecord, now time.Time) (wire.CASetClaims, error) {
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
	if pin.MachineID == "" || claims.MachineID != pin.MachineID || claims.MachineGeneration < pin.Generation {
		return wire.CASetClaims{}, ErrCASetWrongMachine
	}
	if claims.Version < pin.Version {
		return wire.CASetClaims{}, ErrCASetStale
	}
	return claims, nil
}

// CASetRecord pins a host's managed CA set: the machine and installation generation it belongs to and the newest
// version applied (0 before the first set). It moves with each set before the files are written (a failed write then
// leaves the floor at the new set, which a retry of the same version still passes), by whoever writes them: the host
// child in the login user's state dir, or the Windows service under root\, where only administrator operations
// (bind-machine from the elevated pair, set-user, uninstall) set or clear the machine; pb reset keeps it.
//
// A host child that stops sending sets freezes the CA set it last wrote on that machine (the attacker must already run
// code as the login user); a revoked certificate still ends at its own short expiry.
type CASetRecord struct {
	MachineID  string `json:"machine_id"`
	Generation uint64 `json:"generation"`
	Version    uint64 `json:"version"`
}

// maxCASetRecord bounds the record file.
const maxCASetRecord = 4 << 10

// ParseCASetRecord reads a record; none (nil data) is the zero record, which accepts no set.
func ParseCASetRecord(data []byte) (CASetRecord, error) {
	var record CASetRecord
	if data == nil {
		return record, nil
	}
	if len(data) > maxCASetRecord || json.Unmarshal(data, &record) != nil || record.MachineID == "" || record.Generation == 0 {
		return CASetRecord{}, errors.New("the managed SSH CA set record is damaged")
	}
	return record, nil
}

// Next is the record once claims (which passed VerifiedCASet with r) are applied, and whether it changed.
func (r CASetRecord) Next(claims wire.CASetClaims) (CASetRecord, bool) {
	next := CASetRecord{MachineID: claims.MachineID, Generation: claims.MachineGeneration, Version: claims.Version}
	return next, next != r
}
