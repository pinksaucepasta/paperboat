package environment

import (
	"context"
	"crypto/ed25519"
	"errors"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/pinksaucepasta/paperboat/server/internal/audit"
	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"
)

// MaximumVaultPasskeys is how many passkeys can open one account's vault.
const MaximumVaultPasskeys = 5

var (
	ErrVaultPasskeyLimit = errors.New("the vault has five passkeys")
	// ErrVaultPasskeysChanged: a new password came without its wrap for one of the account's passkeys.
	ErrVaultPasskeysChanged = errors.New("the vault's passkeys changed")
	ErrVaultPasskeyKnown    = errors.New("this passkey already opens the vault")

	credentialIDExpression = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)
	transportExpression    = regexp.MustCompile(`^[a-z-]{1,16}$`)
)

// VaultPasskey is one passkey that opens the vault in the console (cli/internal/environmente2ee/vault_passkey.go). The
// server cannot use it: WrappedKey opens only with what the passkey returns in the browser.
type VaultPasskey struct {
	ID         string     `json:"id"`
	Name       string     `json:"name"`
	Salt       []byte     `json:"salt"`
	PublicKey  []byte     `json:"public_key"`
	Signature  []byte     `json:"signature"`
	WrappedKey []byte     `json:"wrapped_key"`
	Transports []string   `json:"transports"`
	CreatedAt  time.Time  `json:"created_at"`
	LastUsedAt *time.Time `json:"last_used_at"`
}

// VaultPasskeys are an account's passkeys. OfferAnswered: the console's one offer to add a passkey was answered.
type VaultPasskeys struct {
	Passkeys      []VaultPasskey `json:"passkeys"`
	OfferAnswered bool           `json:"offer_answered"`
}

// VaultPasskeyWrap is a passkey's key wrapped again for a new password.
type VaultPasskeyWrap struct {
	ID         string `json:"id"`
	WrappedKey []byte `json:"wrapped_key"`
}

// VaultPasskeyAdd names the vault document whose password was wrapped: a vault that changed since is refused.
type VaultPasskeyAdd struct {
	DocumentID string   `json:"document_id"`
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Salt       []byte   `json:"salt"`
	PublicKey  []byte   `json:"public_key"`
	Signature  []byte   `json:"signature"`
	WrappedKey []byte   `json:"wrapped_key"`
	Transports []string `json:"transports"`
}

func passkeyName(name string) (string, error) {
	name = strings.TrimSpace(name)
	if name == "" || !utf8.ValidString(name) || utf8.RuneCountInString(name) > 64 || strings.ContainsFunc(name, unicode.IsControl) {
		return "", ErrProtocolInvalid
	}
	return name, nil
}

func recordPasskeyTx(ctx context.Context, tx *db.Tx, account, event, name string, changes ...audit.Change) error {
	return audit.NewWriter(nil).WriteTx(ctx, tx, audit.Event{ActorUserID: account, ActorType: audit.ActorUser, EventType: event,
		ResourceType: "user", ResourceID: account, TargetName: name, Changes: changes})
}

func (s *Service) VaultPasskeys(ctx context.Context, account string) (VaultPasskeys, error) {
	out := VaultPasskeys{Passkeys: []VaultPasskey{}}
	err := s.db.Pool().QueryRow(ctx, `SELECT passkey_offer_answered FROM paperboat.environment_password_vaults WHERE account_id=$1`, account).Scan(&out.OfferAnswered)
	if errors.Is(err, pgx.ErrNoRows) {
		return out, nil // no vault yet
	}
	if err != nil {
		return VaultPasskeys{}, err
	}
	rows, err := s.db.Pool().Query(ctx, `SELECT credential_id,name,salt,public_key,signature,wrapped_key,transports,created_at,last_used_at
 FROM paperboat.environment_vault_passkeys WHERE account_id=$1 ORDER BY created_at,credential_id`, account)
	if err != nil {
		return VaultPasskeys{}, err
	}
	out.Passkeys, err = pgx.CollectRows(rows, pgx.RowToStructByPos[VaultPasskey])
	return out, err
}

func (s *Service) AddVaultPasskey(ctx context.Context, account string, in VaultPasskeyAdd) error {
	name, err := passkeyName(in.Name)
	if err != nil {
		return err
	}
	if !credentialIDExpression.MatchString(in.ID) || len(in.ID) > 1364 || len(in.Salt) != 32 || !hybridkem.ValidPublicKey(in.PublicKey) ||
		len(in.Signature) != ed25519.SignatureSize || len(in.WrappedKey) != vaultprotocol.WrappedKeyBytes ||
		len(in.Transports) > 8 || slices.ContainsFunc(in.Transports, func(t string) bool { return !transportExpression.MatchString(t) }) {
		return ErrProtocolInvalid
	}
	if in.Transports == nil {
		in.Transports = []string{}
	}
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		vault, err := s.vaultMetadataTx(ctx, tx, account)
		if err != nil {
			return err
		}
		if vault.Head.DocumentID != in.DocumentID {
			return ErrPasswordVaultConflict
		}
		// One the vault's writer did not sign would block every later password change.
		message, err := vaultprotocol.PasskeySignatureMessage(EncodeCanonical, vault.Head.Issuer, account, in.ID, in.Salt, in.PublicKey)
		if err != nil {
			return err
		}
		if !ed25519.Verify(vault.WriterPublicKey[:], message, in.Signature) {
			return ErrProtocolSignature
		}
		var count int
		var known bool
		err = tx.QueryRow(ctx, `SELECT count(*),count(*) FILTER (WHERE credential_id=$2)>0 FROM environment_vault_passkeys WHERE account_id=$1`,
			account, in.ID).Scan(&count, &known)
		switch {
		case err != nil:
			return err
		case known:
			return ErrVaultPasskeyKnown
		case count >= MaximumVaultPasskeys:
			return ErrVaultPasskeyLimit
		}
		if _, err := tx.Exec(ctx, `INSERT INTO environment_vault_passkeys(account_id,credential_id,name,salt,public_key,signature,wrapped_key,transports)
 VALUES($1,$2,$3,$4,$5,$6,$7,$8)`, account, in.ID, name, in.Salt, in.PublicKey, in.Signature, in.WrappedKey, in.Transports); err != nil {
			return err
		}
		if err := answerPasskeyOffer(ctx, tx, account); err != nil {
			return err
		}
		return recordPasskeyTx(ctx, tx, account, "vault.passkey_added", name)
	})
}

func answerPasskeyOffer(ctx context.Context, tx *db.Tx, account string) error {
	_, err := tx.Exec(ctx, `UPDATE environment_password_vaults SET passkey_offer_answered=true WHERE account_id=$1 AND NOT passkey_offer_answered`, account)
	return err
}

// AnswerVaultPasskeyOffer is "Not now": the console does not offer a passkey to this account again.
func (s *Service) AnswerVaultPasskeyOffer(ctx context.Context, account string) error {
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error { return answerPasskeyOffer(ctx, tx, account) })
}

func (s *Service) RenameVaultPasskey(ctx context.Context, account, id, name string) error {
	name, err := passkeyName(name)
	if err != nil {
		return err
	}
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := lockAccountTx(ctx, tx, account); err != nil {
			return err
		}
		var before string
		err := tx.QueryRow(ctx, `SELECT name FROM environment_vault_passkeys WHERE account_id=$1 AND credential_id=$2`, account, id).Scan(&before)
		if errors.Is(err, pgx.ErrNoRows) {
			return ErrNotFound
		}
		if err != nil || before == name {
			return err
		}
		if _, err := tx.Exec(ctx, `UPDATE environment_vault_passkeys SET name=$3 WHERE account_id=$1 AND credential_id=$2`, account, id, name); err != nil {
			return err
		}
		return recordPasskeyTx(ctx, tx, account, "vault.passkey_renamed", name, audit.Change{Field: "name", Before: before, After: name})
	})
}

// VaultPasskeyUsed notes that a passkey just opened the vault.
func (s *Service) VaultPasskeyUsed(ctx context.Context, account, id string) error {
	command, err := s.db.Pool().Exec(ctx, `UPDATE paperboat.environment_vault_passkeys SET last_used_at=now() WHERE account_id=$1 AND credential_id=$2`, account, id)
	if err == nil && command.RowsAffected() == 0 {
		return ErrNotFound
	}
	return err
}

func (s *Service) RemoveVaultPasskey(ctx context.Context, account, id string) error {
	return s.db.InTx(ctx, func(ctx context.Context, tx *db.Tx) error {
		if err := lockAccountTx(ctx, tx, account); err != nil {
			return err
		}
		if id == "" {
			return ErrNotFound
		}
		removed, err := removePasskeysTx(ctx, tx, account, id)
		if err == nil && removed == 0 {
			return ErrNotFound
		}
		return err
	})
}

// removePasskeysTx takes away one passkey of the account, or every one of them (id "").
func removePasskeysTx(ctx context.Context, tx *db.Tx, account, id string) (int, error) {
	rows, err := tx.Query(ctx, `DELETE FROM environment_vault_passkeys WHERE account_id=$1 AND ($2='' OR credential_id=$2) RETURNING name`, account, id)
	if err != nil {
		return 0, err
	}
	names, err := pgx.CollectRows(rows, pgx.RowTo[string])
	if err != nil {
		return 0, err
	}
	for _, name := range names {
		if err := recordPasskeyTx(ctx, tx, account, "vault.passkey_removed", name); err != nil {
			return 0, err
		}
	}
	return len(names), nil
}

// rewrapPasskeysTx goes with a new password: what a passkey unwraps is that password's, so each gets its new wrap. A
// password without one for every passkey is refused, never a passkey dropped.
func rewrapPasskeysTx(ctx context.Context, tx *db.Tx, account string, wraps []VaultPasskeyWrap) error {
	ids := []string{}
	for _, wrap := range wraps {
		if _, err := tx.Exec(ctx, `UPDATE environment_vault_passkeys SET wrapped_key=$3 WHERE account_id=$1 AND credential_id=$2`, account, wrap.ID, wrap.WrappedKey); err != nil {
			return err
		}
		ids = append(ids, wrap.ID)
	}
	var missing bool
	err := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM environment_vault_passkeys WHERE account_id=$1 AND credential_id<>ALL($2::text[]))`, account, ids).Scan(&missing)
	if err == nil && missing {
		return ErrVaultPasskeysChanged
	}
	return err
}
