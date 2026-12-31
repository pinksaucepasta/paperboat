package teaminbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"

	"github.com/pinksaucepasta/paperboat/server/internal/db"
	"github.com/pinksaucepasta/paperboat/server/internal/environment"
	"github.com/pinksaucepasta/paperboat/server/internal/teams"
	"github.com/pinksaucepasta/paperboat/server/internal/workspace"
	"github.com/pinksaucepasta/paperboat/shared/hybridkem"
	"github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

// Manifest grants: the sender seals a stored request's manifest key (Km, never the content key) to the sender's and
// recipient's account vault sharing keys, so an unlocked console can show the file names. The server stores the sealed
// bytes and hands each account only its own grant; it cannot open them.

// MaxManifestGrantLookup bounds the request ids of one lookup.
const (
	MaxManifestGrantLookup = 200
)

type ManifestViewer struct {
	AccountID        string `json:"account_id"`
	SharingPublicKey []byte `json:"sharing_public_key"`
}

type ManifestGrantInput struct {
	AccountID        string `json:"account_id"`
	SharingPublicKey []byte `json:"sharing_public_key"`
	Sealed           []byte `json:"sealed"`
}

type ManifestGrant struct {
	RequestID    string `json:"request_id"`
	Sealed       []byte `json:"sealed"`
	WriterPublic []byte `json:"writer_public"`
}

// ConfigureVaultIssuer names the issuer the account password vaults are bound to (same as recordings).
func (s *Service) ConfigureVaultIssuer(issuer string) { s.vaultIssuer = issuer }

// vaultSharingKeys is each account's current vault sharing public key; accounts without a vault are left out.
func (s *Service) vaultSharingKeys(ctx context.Context, tx *db.Tx, accounts []string) (map[string][]byte, error) {
	rows, err := tx.Query(ctx, `SELECT account_id, envelope FROM environment_password_vaults WHERE account_id = ANY($1)`, accounts)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := make(map[string][]byte, len(accounts))
	for rows.Next() {
		var account string
		var raw []byte
		if err := rows.Scan(&account, &raw); err != nil {
			return nil, err
		}
		metadata, err := environment.ParsePasswordVaultMetadata(raw, s.vaultIssuer, account)
		if err != nil {
			return nil, err
		}
		out[account] = metadata.SharingPublicKey[:]
	}
	return out, rows.Err()
}

// storedViewersTx reads the sender's stored request and its viewers' current vault keys (sender first).
func (s *Service) storedViewersTx(ctx context.Context, tx *db.Tx, sender, id string, sso func(context.Context, *db.Tx, string, string) error) ([]ManifestViewer, error) {
	r, err := readTx(ctx, tx, id, sender)
	if err != nil {
		return nil, err
	}
	if r.SenderAccount != sender || !r.Stored {
		return nil, ErrNotFound
	}
	if err := partyTx(ctx, tx, r, sender, sso); err != nil {
		return nil, err
	}
	accounts := []string{r.SenderAccount}
	if r.RecipientAccount != r.SenderAccount {
		accounts = append(accounts, r.RecipientAccount)
	}
	keys, err := s.sharingKeys(ctx, tx, accounts)
	if err != nil {
		return nil, err
	}
	out := []ManifestViewer{}
	for _, account := range accounts {
		if key := keys[account]; key != nil {
			out = append(out, ManifestViewer{AccountID: account, SharingPublicKey: key})
		}
	}
	return out, nil
}

// StoredViewers is GET .../stored/viewers: the accounts (with a vault) the sender seals the manifest key to.
func (s *Service) StoredViewers(ctx context.Context, sender, id string) ([]ManifestViewer, error) {
	if !safeID.MatchString(sender) || !safeID.MatchString(id) {
		return nil, ErrInvalid
	}
	var out []ManifestViewer
	err := s.db.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		var err error
		out, err = s.storedViewersTx(ctx, tx, sender, id, ssoCheckTx)
		return err
	})
	return out, err
}

// PutManifestGrants is POST .../stored/manifest-grants. Each grant must be sealed to a viewer's current vault key;
// a later seal (a new vault) replaces the earlier one. Grants follow the frozen metadata, which carries the writer
// key the console verifies them with.
func (s *Service) PutManifestGrants(ctx context.Context, sender, id string, in []ManifestGrantInput) (int, error) {
	if !safeID.MatchString(sender) || !safeID.MatchString(id) || len(in) < 1 || len(in) > 2 {
		return 0, ErrInvalid
	}
	for _, g := range in {
		if len(g.Sealed) < 1 || len(g.Sealed) > storedfiles.MaxSealedKeyBytes || len(g.SharingPublicKey) != hybridkem.PublicKeySize {
			return 0, ErrInvalid
		}
	}
	err := s.inStoredTeamTx(ctx, id, func(ctx context.Context, tx *db.Tx) error {
		viewers, err := s.storedViewersTx(ctx, tx, sender, id, teams.SSOGuardTx)
		if err != nil {
			return err
		}
		if _, _, err := readStoredTx(ctx, tx, id); err != nil {
			if errors.Is(err, ErrPending) {
				return ErrConflict
			}
			return err
		}
		seen := map[string]bool{}
		for _, g := range in {
			current := false
			for _, v := range viewers {
				current = current || v.AccountID == g.AccountID && bytes.Equal(v.SharingPublicKey, g.SharingPublicKey)
			}
			if !current || seen[g.AccountID] {
				return ErrConflict
			}
			seen[g.AccountID] = true
			if _, err := tx.Exec(ctx, `INSERT INTO paperboat.team_inbox_manifest_grants(request_id,account_id,sharing_public,sealed) VALUES($1,$2,$3,$4)
 ON CONFLICT(request_id,account_id) DO UPDATE SET sharing_public=EXCLUDED.sharing_public,sealed=EXCLUDED.sealed,created_at=now()`, id, g.AccountID, g.SharingPublicKey, g.Sealed); err != nil {
				return err
			}
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return len(in), nil
}

// ManifestGrants is GET /v1/team-inbox/manifest-grants: the caller's own grants for the listed requests it is still a
// party to. Other accounts' grants, unknown ids and requests whose team's SSO sign-in is due are absent.
func (s *Service) ManifestGrants(ctx context.Context, account string, ids []string) ([]ManifestGrant, error) {
	if !safeID.MatchString(account) || len(ids) < 1 || len(ids) > MaxManifestGrantLookup {
		return nil, ErrInvalid
	}
	for _, id := range ids {
		if !safeID.MatchString(id) {
			return nil, ErrInvalid
		}
	}
	out := []ManifestGrant{}
	err := s.db.InReadOnlySnapshot(ctx, func(ctx context.Context, tx *db.Tx) error {
		out = out[:0]
		pin, _ := workspace.Pinned(ctx)
		rows, err := tx.Query(ctx, `SELECT g.request_id,g.sealed,r.stored_metadata FROM paperboat.team_inbox_manifest_grants g
 JOIN paperboat.team_inbox_requests r USING(request_id)
 WHERE g.account_id=$1 AND g.request_id=ANY($2) AND (r.sender_account=$1 OR r.recipient_account=$1) AND NOT `+RecipientSSODue+`
 AND r.stored_prefix IS NOT NULL AND r.stored_metadata IS NOT NULL AND ($3='' OR r.team_id=$3) ORDER BY g.request_id`, account, ids, pin.TeamID)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var g ManifestGrant
			var raw []byte
			if err := rows.Scan(&g.RequestID, &g.Sealed, &raw); err != nil {
				return err
			}
			var m struct {
				WriterPublic []byte `json:"writer_public"`
			}
			if err := json.Unmarshal(raw, &m); err != nil || len(m.WriterPublic) != 32 {
				return ErrInvalid
			}
			g.WriterPublic = m.WriterPublic
			out = append(out, g)
		}
		return rows.Err()
	})
	return out, err
}
