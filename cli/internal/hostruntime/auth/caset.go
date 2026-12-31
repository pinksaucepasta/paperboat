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
	ErrCASetWrongOwner   = errors.New("managed SSH CA set is for another account than the one pinned here")
)

// VerifiedCASet returns the claims of a managed-SSH CA set the server signed (header typ wire.CASetType, kid in the
// JWKS) when they hold at now (wire.CASetClaims.Check: principal pb:<machine>, key cap, revoked key IDs for this
// machine, iat/exp) and fit pin. The host child pins its own registration's machine (no owner): the set must be that
// machine's, at no lower installation generation and no older version. The Windows service pins the owner account it
// confirmed with the server (pb login, pairing, recipe-bind): the machine comes from the set itself, held to the same floors while it stays the same machine
// and, when it changes (this computer paired again), issued after the last set applied. A pin of a team's machine
// (OneMachine) takes the sets of that one machine only.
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
	if pin.OwnerAccountID != "" && claims.OwnerAccountID != pin.OwnerAccountID {
		return wire.CASetClaims{}, ErrCASetWrongOwner
	}
	if (pin.OwnerAccountID == "" || pin.OneMachine) && (pin.MachineID == "" || claims.MachineID != pin.MachineID) {
		return wire.CASetClaims{}, ErrCASetWrongMachine
	}
	if claims.MachineID != pin.MachineID || pin.Generation == 0 {
		if claims.IssuedAt <= pin.IssuedAt {
			return wire.CASetClaims{}, ErrCASetStale
		}
		return claims, nil
	}
	if claims.MachineGeneration < pin.Generation {
		return wire.CASetClaims{}, ErrCASetWrongMachine
	}
	if claims.Version < pin.Version {
		return wire.CASetClaims{}, ErrCASetStale
	}
	return claims, nil
}

// CASetRecord pins a host's managed CA set: the owner account (Windows service only), the machine and installation
// generation of the newest set applied, its version and its issue time. It moves with each set before the files are
// written (a failed write then leaves the floor at the new set, which a retry of the same version still passes), by
// whoever writes them: the host child in the login user's state dir, or the Windows service under root\, where only
// the elevated pb pair, recipe-bind and the login user's own pb login (bind-owner, verified by the service with the
// server) name the owner; set-user and uninstall clear it; pb reset keeps it.
//
// A host child that stops sending sets freezes the CA set it last wrote on that machine (the attacker must already run
// code as the login user); a revoked certificate still ends at its own short expiry.
type CASetRecord struct {
	OwnerAccountID string `json:"owner_account_id,omitempty"`
	MachineID      string `json:"machine_id,omitempty"`
	// OneMachine: the owner is trusted for MachineID alone. A team's machine is kept under the account of who first added
	// it, who need not be anybody the administrator confirmed or a member any more.
	OneMachine bool   `json:"one_machine,omitempty"`
	Generation uint64 `json:"generation,omitempty"`
	Version    uint64 `json:"version,omitempty"`
	IssuedAt   int64  `json:"issued_at,omitempty"`
}

// maxCASetRecord bounds the record file.
const maxCASetRecord = 4 << 10

// ParseCASetRecord reads a record; none (nil data) is the zero record, which accepts no set. A record names an owner
// (bound, maybe before any set) or a machine at a real generation.
func ParseCASetRecord(data []byte) (CASetRecord, error) {
	var record CASetRecord
	if data == nil {
		return record, nil
	}
	if len(data) > maxCASetRecord || json.Unmarshal(data, &record) != nil ||
		record.OwnerAccountID == "" && (record.MachineID == "" || record.Generation == 0) {
		return CASetRecord{}, errors.New("the managed SSH CA set record is damaged")
	}
	return record, nil
}

// Next is the record once claims (which passed VerifiedCASet with r) are applied, and whether it changed. The issue time
// never goes back.
func (r CASetRecord) Next(claims wire.CASetClaims) (CASetRecord, bool) {
	next := CASetRecord{OwnerAccountID: r.OwnerAccountID, OneMachine: r.OneMachine, MachineID: claims.MachineID, Generation: claims.MachineGeneration,
		Version: claims.Version, IssuedAt: max(r.IssuedAt, claims.IssuedAt)}
	return next, next != r
}
