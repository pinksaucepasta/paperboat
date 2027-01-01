// Package environmentmanager carries out ENV operations against the server: unlocking, changing and recovering vaults,
// and sharing a team's keys.
package environmentmanager

import (
	"bytes"
	"context"
	"errors"
	"fmt"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
)

// ErrVaultTeamTooLarge reports that team ENV operations carry at most vaultprotocol.MaximumTeamMembers members (server code vault_team_too_large).
var ErrVaultTeamTooLarge = errors.New("Team ENV supports teams of up to 10,000 members; this team has more, so its ENV keys cannot be rotated or shared. Nothing was changed.")

var ErrVaultChanged = errors.New("ENV vault changed; unlock the current vault before retrying")
var ErrVaultLocked = errors.New("ENV vault is locked; run `pb env unlock` before changing ENV keys or values")
var ErrVaultPending = errors.New("ENV vault publication is pending; run `pb env resume` before retrying")

// ErrVaultPasskeysChanged means a passkey was added in the console while the password was being changed; nothing was changed.
var ErrVaultPasskeysChanged = errors.New("a passkey was added to your vault meanwhile, so the password was not changed; run the command again")

// ErrVaultNotSetUp means this computer holds no ENV vault for the signed-in account.
var ErrVaultNotSetUp = errors.New("ENV is not set up on this computer")

// ErrNoRotationInProgress means a rotation cancel found no uncommitted personal rotation.
var ErrNoRotationInProgress = errors.New("no personal ENV key rotation is in progress")

type PasswordVaultClient interface {
	GetPasswordVault(context.Context) (api.PasswordVaultHead, error)
	PutPasswordVault(context.Context, []byte, []environmente2ee.VaultPasskeyWrap) (api.PasswordVaultHead, error)
	VaultPasskeyKeys(context.Context) ([]environmente2ee.VaultPasskey, error)
}

// PasswordVault owns local custody and publication reconciliation. None of these
// operations authorizes enrollment, team membership, or host execution.
type PasswordVault struct {
	WorkspaceID string
	Client      PasswordVaultClient
	Store       config.ProfileStore
	Issuer      string
	AccountID   string
	// WindowsNames says whether the scope being edited reaches a Windows machine,
	// where environment variable names are case-insensitive: two names of one
	// scope that differ only by case would be one variable there. Nil means it
	// does not; it is asked beside the vault and the scope.
	WindowsNames func(context.Context) (bool, error)
}

// vaultIntegrityFailure owns an in-memory API verification failure, preserving
// parser evidence while retaining the manager's deliberate integrity category.
type vaultIntegrityFailure struct{ cause error }

func (*vaultIntegrityFailure) Error() string { return "ENV encrypted state failed verification" }
func (failure *vaultIntegrityFailure) Is(target error) bool {
	return failure != nil && target == ErrIntegrity
}
func (failure *vaultIntegrityFailure) Unwrap() error {
	if failure == nil {
		return nil
	}
	return failure.cause
}

// OwnsIntegrityFailure recognizes this package's direct verification owner.
// It does not bless independent joined operational failures.
func OwnsIntegrityFailure(err error) bool {
	failure, ok := err.(*vaultIntegrityFailure)
	return ok && failure != nil && api.OwnsENVIntegrityFailure(failure.cause)
}
func wrapVaultIntegrityFailure(err error) error {
	if api.OwnsENVIntegrityFailure(err) {
		return &vaultIntegrityFailure{cause: err}
	}
	return err
}

func (v PasswordVault) lock() (func() error, error) {
	if v.Client == nil || v.Issuer == "" || v.AccountID == "" {
		return nil, environmente2ee.ErrInvalid
	}
	return v.Store.LockEnvironmentMutations(v.Issuer, v.AccountID, "password_vault")
}

func (v PasswordVault) current(ctx context.Context) (environmente2ee.VaultHead, []byte, error) {
	state, err := v.Client.GetPasswordVault(ctx)
	if err != nil {
		return environmente2ee.VaultHead{}, nil, wrapVaultIntegrityFailure(err)
	}
	head, raw, err := api.DecodePasswordVaultHead(state)
	if err != nil {
		return environmente2ee.VaultHead{}, nil, wrapVaultIntegrityFailure(err)
	}
	if head.Issuer != v.Issuer || head.AccountID != v.AccountID {
		return environmente2ee.VaultHead{}, nil, ErrIntegrity
	}
	return head, raw, nil
}

// ErrVaultExists is InitializeWithRecovery's for an account that has a vault; nothing was changed.
var ErrVaultExists = fmt.Errorf("this account's variables are set up already: %w", ErrVaultChanged)

// InitializeWithRecovery accepts a code already displayed/saved by the caller.
func (v PasswordVault) InitializeWithRecovery(ctx context.Context, password, recoveryCode []byte) (resultErr error) {
	unlock, err := v.lock()
	if err != nil {
		return err
	}
	defer func() { resultErr = joinUnlockError(resultErr, unlock) }()
	local, err := v.Store.LoadPasswordVault(v.Issuer, v.AccountID)
	defer local.Clear()
	if err == nil {
		return ErrVaultExists
	}
	if !vaultCredentialAbsentOnly(err) {
		return err
	}
	if _, _, err := v.current(ctx); !vaultAPIResourceAbsentOnly(err) {
		if err == nil {
			return ErrVaultExists
		}
		return err
	}
	keys, err := environmente2ee.NewVaultKeys()
	if err != nil {
		return err
	}
	defer keys.Clear()
	payload, err := keys.MarshalBinary()
	if err != nil {
		return err
	}
	defer clear(payload)
	initial := environmente2ee.VaultHead{Issuer: v.Issuer, AccountID: v.AccountID, Generation: 1}
	protection, err := environmente2ee.NewVaultProtection(ctx, initial, password, recoveryCode, keys.WriterSeed)
	if err != nil {
		return err
	}
	raw, head, err := environmente2ee.SealProtectedVault(ctx, initial, environmente2ee.DocumentID{}, protection, payload)
	if err != nil {
		return err
	}
	local.Pending = &config.PasswordVaultPending{Head: head, Envelope: raw, Payload: payload}
	if err := v.Store.SavePasswordVault(local); err != nil {
		return err
	}
	return v.publish(ctx, &local)
}

func (v PasswordVault) Unlock(ctx context.Context, password []byte) (resultErr error) {
	unlock, err := v.lock()
	if err != nil {
		return err
	}
	defer func() { resultErr = joinUnlockError(resultErr, unlock) }()
	local, err := v.Store.LoadPasswordVault(v.Issuer, v.AccountID)
	defer local.Clear()
	if err != nil && !vaultCredentialAbsentOnly(err) {
		return err
	}
	if local.Pending != nil {
		head, _, err := v.current(ctx)
		if err != nil {
			return err
		}
		if head != local.Head && head != local.Pending.Head {
			return ErrVaultChanged
		}
		nextPayload, err := environmente2ee.OpenPasswordVault(ctx, local.Pending.Head, password, local.Pending.Envelope)
		if err != nil {
			return err
		}
		defer clear(nextPayload)
		var previousPayload []byte
		if head == local.Head {
			previousPayload, err = environmente2ee.OpenPasswordVault(ctx, local.Head, password, local.Envelope)
			// Password replacement can make the successor password unable to
			// open the committed envelope. Exact successor publication needs
			// only successor keys; unfinished rotation still needs both.
			requiresPrevious := local.Operation != nil && local.Operation.Kind == "personal-rotate"
			if err != nil && (requiresPrevious || !errors.Is(err, environmente2ee.ErrVaultUnlock)) {
				return err
			}
			defer clear(previousPayload)
		}
		local.Clear()
		local.Payload, local.Pending.Payload = previousPayload, nextPayload
		return v.Store.SavePasswordVault(local)
	}
	head, raw, err := v.current(ctx)
	if err != nil {
		return err
	}
	if local.Operation != nil && head != local.Head {
		return ErrVaultChanged
	}
	if head.Generation < local.Head.Generation || head.Generation == local.Head.Generation && head.ID != local.Head.ID {
		return ErrAuthorityFork
	}
	payload, err := environmente2ee.OpenPasswordVault(ctx, head, password, raw)
	if err != nil {
		return err
	}
	defer clear(payload)
	keys, err := environmente2ee.ParseVaultKeys(payload)
	if err != nil {
		return ErrIntegrity
	}
	keys.Clear()
	if local.Operation != nil {
		local.Clear()
		local.Payload = payload
		return v.Store.SavePasswordVault(local)
	}
	return v.Store.SavePasswordVault(config.PasswordVaultRecord{Head: head, Envelope: raw, Payload: payload})
}

// ChangePassword also supports surviving-unlocked-machine recovery: the old
// password is not needed when usable keys remain in authorized secure custody.
func (v PasswordVault) ChangePassword(ctx context.Context, password []byte) (resultErr error) {
	unlock, err := v.lock()
	if err != nil {
		return err
	}
	defer func() { resultErr = joinUnlockError(resultErr, unlock) }()
	local, err := v.Store.LoadPasswordVault(v.Issuer, v.AccountID)
	if err != nil {
		return err
	}
	defer local.Clear()
	if local.Pending != nil || local.Operation != nil {
		return ErrVaultPending
	}
	if len(local.Payload) == 0 {
		return ErrVaultLocked
	}
	head, _, err := v.current(ctx)
	if err != nil {
		return err
	}
	if head != local.Head {
		return ErrVaultChanged
	}
	keys, err := environmente2ee.ParseVaultKeys(local.Payload)
	if err != nil {
		return ErrIntegrity
	}
	keys.Clear()
	protection, err := environmente2ee.PasswordVaultProtection(local.Envelope)
	if err != nil {
		return ErrIntegrity
	}
	protection, err = environmente2ee.ReplaceVaultPassword(ctx, head, protection, password)
	if err != nil {
		return err
	}
	passkeys, err := v.passkeysFor(ctx, head, protection, password)
	if err != nil {
		return err
	}
	return v.stageVault(ctx, &local, protection, local.Payload, passkeys)
}

// passkeysFor wraps a new password for every passkey that opens the vault in the console, so they go on opening it.
func (v PasswordVault) passkeysFor(ctx context.Context, head environmente2ee.VaultHead, protection environmente2ee.VaultProtection, password []byte) ([]environmente2ee.VaultPasskeyWrap, error) {
	passkeys, err := v.Client.VaultPasskeyKeys(ctx)
	if err != nil {
		return nil, err
	}
	passkeys, err = environmente2ee.RewrapVaultPasskeys(ctx, head, protection, password, passkeys)
	if err != nil {
		return nil, err
	}
	wraps := make([]environmente2ee.VaultPasskeyWrap, 0, len(passkeys))
	for _, p := range passkeys {
		wraps = append(wraps, environmente2ee.VaultPasskeyWrap{ID: p.ID, WrappedKey: p.WrappedKey})
	}
	return wraps, nil
}

func (v PasswordVault) Resume(ctx context.Context) (resultErr error) {
	unlock, err := v.lock()
	if err != nil {
		return err
	}
	defer func() { resultErr = joinUnlockError(resultErr, unlock) }()
	local, err := v.Store.LoadPasswordVault(v.Issuer, v.AccountID)
	if err != nil {
		return err
	}
	defer local.Clear()
	if local.Operation != nil {
		return v.publishOperation(ctx, &local)
	}
	if local.Pending == nil {
		return nil
	}
	return v.publish(ctx, &local)
}

func (v PasswordVault) publish(ctx context.Context, local *config.PasswordVaultRecord) error {
	pending := local.Pending
	if pending == nil {
		return environmente2ee.ErrInvalid
	}
	state, err := v.Client.PutPasswordVault(ctx, pending.Envelope, pending.Passkeys)
	if refused := (*api.APIError)(nil); errors.As(err, &refused) && refused.Code == "vault_passkeys_changed" {
		local.Pending = nil // refused for good: its wraps leave a passkey out
		return errors.Join(ErrVaultPasskeysChanged, v.Store.SavePasswordVault(*local))
	}
	if err != nil {
		return wrapVaultIntegrityFailure(err)
	} // Keep exact pending bytes for an idempotent retry.
	head, _, err := api.DecodePasswordVaultHead(state)
	if err != nil {
		return wrapVaultIntegrityFailure(err)
	}
	if head != pending.Head {
		return ErrIntegrity
	}
	next := config.PasswordVaultRecord{Head: pending.Head, Envelope: pending.Envelope, Payload: bytes.Clone(pending.Payload)}
	if err := v.Store.SavePasswordVault(next); err != nil {
		next.Clear()
		return err
	}
	local.Clear()
	local.Head, local.Envelope, local.Payload, local.Pending = next.Head, next.Envelope, next.Payload, nil
	return nil
}

// ReplaceRecovery enables/replaces a previously displayed code, or disables with nil.
// Neither the old code nor the master password is required while unlocked.
func (v PasswordVault) ReplaceRecovery(ctx context.Context, code []byte) (resultErr error) {
	unlock, err := v.lock()
	if err != nil {
		return err
	}
	defer func() { resultErr = joinUnlockError(resultErr, unlock) }()
	local, err := v.Store.LoadPasswordVault(v.Issuer, v.AccountID)
	if err != nil {
		return err
	}
	defer local.Clear()
	if local.Pending != nil || local.Operation != nil {
		return ErrVaultPending
	}
	if len(local.Payload) == 0 {
		return ErrVaultLocked
	}
	head, _, err := v.current(ctx)
	if err != nil {
		return err
	}
	if head != local.Head {
		return ErrVaultChanged
	}
	protection, err := environmente2ee.PasswordVaultProtection(local.Envelope)
	if err != nil {
		return ErrIntegrity
	}
	protection, err = environmente2ee.ReplaceVaultRecovery(ctx, head, protection, code)
	if err != nil {
		return err
	}
	return v.stageVault(ctx, &local, protection, local.Payload, nil)
}

// Recover never restores machine credentials or grants membership. The caller must
// display and acknowledge the replacement code before calling this operation.
func (v PasswordVault) Recover(ctx context.Context, code, password, replacementCode []byte) (resultErr error) {
	if len(replacementCode) == 0 {
		return environmente2ee.ErrInvalid
	}
	unlock, err := v.lock()
	if err != nil {
		return err
	}
	defer func() { resultErr = joinUnlockError(resultErr, unlock) }()
	local, err := v.Store.LoadPasswordVault(v.Issuer, v.AccountID)
	defer local.Clear()
	if err != nil && !vaultCredentialAbsentOnly(err) {
		return err
	}
	if local.Pending != nil || local.Operation != nil {
		return ErrVaultPending
	}
	head, raw, err := v.current(ctx)
	if err != nil {
		return err
	}
	if head.Generation < local.Head.Generation || head.Generation == local.Head.Generation && head.ID != local.Head.ID {
		return ErrAuthorityFork
	}
	payload, err := environmente2ee.OpenRecoveryVault(ctx, head, code, raw)
	if err != nil {
		return err
	}
	defer clear(payload)
	protection, err := environmente2ee.PasswordVaultProtection(raw)
	if err != nil {
		return ErrIntegrity
	}
	protection, err = environmente2ee.ReplaceVaultPassword(ctx, head, protection, password)
	if err != nil {
		return err
	}
	protection, err = environmente2ee.ReplaceVaultRecovery(ctx, head, protection, replacementCode)
	if err != nil {
		return err
	}
	passkeys, err := v.passkeysFor(ctx, head, protection, password)
	if err != nil {
		return err
	}
	local.Clear()
	local = config.PasswordVaultRecord{Head: head, Envelope: raw, Payload: payload}
	return v.stageVault(ctx, &local, protection, payload, passkeys)
}

func (v PasswordVault) stageVault(ctx context.Context, local *config.PasswordVaultRecord, protection environmente2ee.VaultProtection, payload []byte, passkeys []environmente2ee.VaultPasskeyWrap) error {
	head := local.Head
	raw, next, err := environmente2ee.SealProtectedVault(ctx, environmente2ee.VaultHead{Issuer: v.Issuer, AccountID: v.AccountID, Generation: head.Generation + 1}, head.ID, protection, payload)
	if err != nil {
		return err
	}
	local.Pending = &config.PasswordVaultPending{Head: next, Envelope: raw, Payload: payload, Passkeys: passkeys}
	if err := v.Store.SavePasswordVault(*local); err != nil {
		return err
	}
	return v.publish(ctx, local)
}

func (v PasswordVault) scopeWorkspace(kind, owner string) string {
	if kind == "team" {
		return owner
	}
	return v.WorkspaceID
}
