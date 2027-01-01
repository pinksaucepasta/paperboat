// Command environmentvault-wasm is the console's ENV engine, built for js/wasm: it opens and seals the vaults in the
// browser, so the server never sees a value.
package main

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"sync"

	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"

	"github.com/pinksaucepasta/paperboat/cli/internal/dotenv"
	env "github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/recording"
)

type vaultState struct {
	Issuer     string `json:"issuer"`
	Account    string `json:"account_id"`
	Generation uint64 `json:"generation"`
	DocumentID string `json:"document_id"`
	Envelope   string `json:"envelope"`
}
type scopeState = vaultprotocol.VaultScopeState
type request struct {
	Records        []recordState   `json:"records"`
	RecordSequence uint64          `json:"record_sequence"`
	Deleted        bool            `json:"deleted"`
	WorkspaceID    string          `json:"workspace_id"`
	LayerRecipient *layerRecipient `json:"recipient_metadata"`
	Envelope       string          `json:"envelope"`
	Candidate      *scopeState     `json:"candidate"`
	Teams          []teamState     `json:"teams"`

	Team       *teamState     `json:"team"`
	Sharing    []sharingState `json:"sharing"`
	Grant      *grantState    `json:"grant"`
	Recipient  string         `json:"recipient"`
	Operation  string         `json:"operation_id"`
	Membership uint64         `json:"membership_generation"`
	Remove     []string       `json:"remove_account_ids"`
	TotalLoss  bool           `json:"confirm_total_loss"`

	Action         string       `json:"action"`
	Vault          vaultState   `json:"vault"`
	Scope          *scopeState  `json:"scope"`
	Kind           string       `json:"kind"`
	Owner          string       `json:"owner"`
	Machine        string       `json:"machine"`
	Name           string       `json:"name"`
	Password       string       `json:"password"`
	Code           string       `json:"code"`
	Inventory      []scopeState `json:"inventory"`
	KeyEpoch       uint64       `json:"key_epoch"`
	EnableRecovery bool         `json:"enable_recovery"`

	TeamID     string            `json:"team_id"`
	Viewers    []recordingViewer `json:"viewers"`
	Generation int64             `json:"generation"`
	Sealed     string            `json:"sealed"`
	// ResetPublicKey is the reset key the recording key being replaced carries (the team owner's ENV writer key).
	ResetPublicKey string           `json:"reset_public_key"`
	RecordingID    string           `json:"recording_id"`
	KeyGeneration  int64            `json:"key_generation"`
	ViewerKey      *recordingSealed `json:"viewer_key"`
	Chain          []recordingLink  `json:"chain"`
	Handle         string           `json:"handle"`
	File           string           `json:"file"`           // recording-segment: one segment file
	NameSealed     string           `json:"name_sealed"`    // recording-names-open: what the recording is called, and
	CommandSealed  string           `json:"command_sealed"` // what ran in it (either may be empty)
	KeySealed      string           `json:"key_sealed"`     // recording-share-create, -open: the recording's data key
	SecretSealed   string           `json:"secret_sealed"`  // recording-share-secret, recording-name-seal: a share's secret
	Secret         string           `json:"secret"`         // recording-share-open: the secret behind the link's "#"

	// Named vaults, byte fields standard base64 as the server sends them.
	VaultWraps      []env.NamedVaultWrap `json:"vault_wraps"`
	RecipePublicKey []byte               `json:"recipe_public_key"`
	TokenID         string               `json:"token_id"`

	// named-vault-values: the vault's sealed values.
	ValuesEnvelope []byte `json:"values_envelope"`

	// What records-write and named-vault-values set (or, with `deleted`, remove): typed values, the text of a .env
	// file, or variables copied from another place, whose values are opened and sealed again without leaving here.
	Values    []dotenv.Variable `json:"values"`
	Text      string            `json:"text"`
	Copy      []recordState     `json:"copy"`
	CopyVault *copyVault        `json:"copy_vault"`
	// WindowsNames: the variables reach a Windows machine, where names that differ only by case are the same.
	WindowsNames bool `json:"windows_names"`

	// Passkey is the passkey that opens the vault (passkey-unlock) or is to open it (passkey-add: its ID alone); PRF is what
	// it returned. Passkeys are the account's own, for which "password" wraps the new password.
	Passkey  env.VaultPasskey   `json:"passkey"`
	PRF      []byte             `json:"prf"`
	Passkeys []env.VaultPasskey `json:"passkeys"`

	// stored-names: stored team-inbox requests whose file names this account may read.
	StoredManifests []storedManifest `json:"stored_manifests"`
}

type engine struct {
	mu          sync.Mutex
	keys        env.VaultKeys
	head        env.VaultHead
	raw         []byte
	pendingRaw  []byte
	pendingHead env.VaultHead
	pendingKeys *env.VaultKeys
	recordings  map[string]*recording.Reader
}

func decode(s string) ([]byte, error) { return base64.RawURLEncoding.Strict().DecodeString(s) }
func encoded(raw []byte) string       { return base64.RawURLEncoding.EncodeToString(raw) }
func digest(id env.DocumentID) string { return "sha256:" + hex.EncodeToString(id[:]) }
func (s vaultState) verified() (env.VaultHead, []byte, error) {
	raw, err := decode(s.Envelope)
	if err != nil {
		return env.VaultHead{}, nil, env.ErrInvalid
	}
	head, _, err := env.InspectPasswordVault(raw)
	if err != nil {
		return env.VaultHead{}, nil, err
	}
	if head.Issuer != s.Issuer || head.AccountID != s.Account || head.Generation != s.Generation || digest(head.ID) != s.DocumentID {
		return env.VaultHead{}, nil, env.ErrInvalid
	}
	return head, raw, nil
}
func (e *engine) clear() {
	e.closeRecordings()
	e.keys.Clear()
	clear(e.raw)
	clear(e.pendingRaw)
	if e.pendingKeys != nil {
		e.pendingKeys.Clear()
	}
	e.raw = nil
	e.pendingRaw = nil
	e.pendingKeys = nil
	e.head = env.VaultHead{}
}

// wrongSecret is a mistyped password or recovery code: the person can solve it, so the page shows no reference for support.
type wrongSecret string

func (e wrongSecret) Error() string { return string(e) }

const wrongPassword = wrongSecret("That password isn’t right.")

// errVaultChanged: the keys held here open nothing any more, so the page locks (main_js.go).
var errVaultChanged = errors.New("Your variables changed on another machine or are locked. Unlock them and try again.")

func (e *engine) current(s vaultState) error {
	if s.Account != e.head.AccountID {
		e.clear()
		return errVaultChanged
	}
	if e.pendingRaw == nil && s.Generation < e.head.Generation { // read before this browser's own change
		return errors.New("Your variables just changed. Try again.")
	}
	h, _, err := s.verified()
	if err != nil || h != e.head || len(e.raw) == 0 {
		if e.pendingRaw != nil {
			return errors.New("Your variables just changed. Try again.")
		}
		return errVaultChanged
	}
	if e.pendingRaw != nil {
		return errors.New("An encrypted vault update is pending. Retry that publication or lock and unlock the current vault.")
	}
	return nil
}
func (e *engine) stage(ctx context.Context, h env.VaultHead, previous env.DocumentID, protection env.VaultProtection, keys env.VaultKeys) (any, error) {
	payload, err := keys.MarshalBinary()
	if err != nil {
		return nil, err
	}
	defer clear(payload)
	raw, next, err := env.SealProtectedVault(ctx, h, previous, protection, payload)
	if err != nil {
		return nil, err
	}
	e.pendingRaw = raw
	e.pendingHead = next
	return map[string]any{"envelope": encoded(raw), "document_id": digest(next.ID)}, nil
}
func (e *engine) run(ctx context.Context, r request) (any, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	switch r.Action {
	case "record-names":
		return e.recordNames(ctx, r)
	case "records-write":
		return e.writeRecords(ctx, r)
	case "scope-create":
		return e.createScope(ctx, r)
	case "recipe-token":
		return newRecipeToken(r)
	case "dotenv":
		return readDotenv(r)
	case "scope-candidate", "scope-reconcile":
		return e.reconcileScope(r)
	case "personal-rotate", "personal-rotate-scope":
		return e.rotatePersonal(ctx, r)
	case "named-vault-wraps", "named-vault-recipe-wrap", "named-vault-values":
		return e.namedVault(ctx, r)
	case "status":
		account := e.head.AccountID
		if e.pendingRaw != nil {
			account = e.pendingHead.AccountID
		}
		if account != r.Vault.Account {
			e.clear()
		}
		recovery := false
		if len(e.raw) > 0 {
			p, err := env.PasswordVaultProtection(e.raw)
			recovery = err == nil && p.Recovery != nil
		}
		return map[string]any{"unlocked": len(e.raw) > 0 && e.head.AccountID == r.Vault.Account, "recovery_enabled": recovery}, nil
	case "lock":
		e.clear()
		return map[string]bool{"locked": true}, nil
	case "recovery-code":
		code, err := env.GenerateVaultRecoveryCode()
		defer clear(code)
		if err != nil {
			return nil, err
		}
		return map[string]string{"code": string(code)}, nil
	case "commit":
		h, raw, err := r.Vault.verified()
		if err == nil && e.pendingRaw == nil && h == e.head && len(e.raw) > 0 && bytes.Equal(raw, e.raw) {
			return map[string]bool{"unlocked": true}, nil
		}
		if err != nil || e.pendingRaw == nil || h != e.pendingHead || !bytes.Equal(raw, e.pendingRaw) {
			return nil, env.ErrInvalid
		}
		if e.pendingKeys != nil {
			e.keys.Clear()
			e.keys = *e.pendingKeys
			e.pendingKeys = nil
		}
		clear(e.raw)
		e.raw = raw
		e.head = h
		clear(e.pendingRaw)
		e.pendingRaw = nil
		return map[string]bool{"unlocked": true}, nil
	case "refused": // the server answered that it did not take the pending vault: the open one stands
		clear(e.pendingRaw)
		e.pendingRaw = nil
		if e.pendingKeys != nil {
			e.pendingKeys.Clear()
			e.pendingKeys = nil
		}
		return map[string]bool{"unlocked": len(e.raw) > 0}, nil
	case "initialize":
		if e.pendingRaw != nil {
			return nil, errors.New("A vault initialization is already pending.")
		}
		if r.Vault.Issuer == "" || r.Vault.Account == "" || len(r.Password) < 1 {
			return nil, env.ErrInvalid
		}
		keys, err := env.NewVaultKeys()
		if err != nil {
			return nil, err
		}
		password := []byte(r.Password)
		defer clear(password)
		code := []byte(r.Code)
		defer clear(code)
		h := env.VaultHead{Issuer: r.Vault.Issuer, AccountID: r.Vault.Account, Generation: 1}
		protection, err := env.NewVaultProtection(ctx, h, password, code, keys.WriterSeed)
		if err != nil {
			keys.Clear()
			return nil, err
		}
		out, err := e.stage(ctx, h, env.DocumentID{}, protection, keys)
		if err != nil {
			keys.Clear()
			return nil, err
		}
		e.pendingKeys = &keys
		return out, nil
	case "reset-vault":
		if e.pendingRaw != nil {
			return nil, errors.New("A vault update is already pending.")
		}
		old, raw, err := r.Vault.verified()
		if err != nil || r.KeyEpoch == 0 || len(r.Inventory) > 513 {
			return nil, env.ErrInvalid
		}
		oldProtection, err := env.PasswordVaultProtection(raw)
		if err != nil {
			return nil, err
		}
		keys, err := env.NewVaultKeys()
		if err != nil {
			return nil, err
		}
		keys.PersonalEpoch = r.KeyEpoch + 1
		signer := ed25519.NewKeyFromSeed(keys.WriterSeed)
		defer clear(signer)
		protection := env.VaultProtection{WriterPublic: signer.Public().(ed25519.PublicKey), Password: env.VaultCredential{Epoch: oldProtection.Password.Epoch}, RecoveryEpoch: oldProtection.RecoveryEpoch + 1}
		password := []byte(r.Password)
		defer clear(password)
		protection, err = env.ReplaceVaultPassword(ctx, old, protection, password)
		if err != nil {
			keys.Clear()
			return nil, err
		}
		h := old
		h.Generation++
		h.ID = env.DocumentID{}
		out, err := e.stage(ctx, h, old.ID, protection, keys)
		if err != nil {
			keys.Clear()
			return nil, err
		}
		e.pendingKeys = &keys
		replacements := []string{}
		seen := map[string]bool{}
		for _, state := range r.Inventory {
			if state.OwnerKind != "personal" || state.OwnerID != old.AccountID || state.KeyEpoch != r.KeyEpoch || state.Revision == 0 || seen[state.WorkspaceID+"\x00"+state.MachineID] {
				e.clear()
				return nil, env.ErrInvalid
			}
			seen[state.WorkspaceID+"\x00"+state.MachineID] = true
			previous, err := env.ParseDocumentID(state.DocumentID)
			if err != nil {
				e.clear()
				return nil, err
			}
			scope, err := env.SealVaultScope(ctx, env.VaultScopeClaims{Issuer: old.Issuer, OwnerKind: "personal", OwnerID: old.AccountID, MachineID: state.MachineID, WorkspaceID: state.WorkspaceID, KeyEpoch: keys.PersonalEpoch, Revision: state.Revision + 1, Previous: previous[:], WriterAccount: old.AccountID, WriterVaultGeneration: h.Generation}, keys.PersonalKey, keys.WriterSeed, map[string][]byte{})
			if err != nil {
				e.clear()
				return nil, err
			}
			replacements = append(replacements, encoded(scope.Raw))
		}
		result := out.(map[string]any)
		result["scope_envelopes"] = replacements
		return result, nil
	case "password-check", "passkey-add":
		h, raw, err := r.Vault.verified()
		if err != nil {
			return nil, err
		}
		password := []byte(r.Password)
		defer clear(password)
		defer clear(r.PRF)
		if r.Action == "password-check" {
			payload, err := env.OpenPasswordVault(ctx, h, password, raw)
			clear(payload)
			if errors.Is(err, env.ErrVaultUnlock) {
				return nil, wrongPassword
			}
			return map[string]bool{"right": true}, err
		}
		return env.NewVaultPasskey(ctx, h, password, raw, r.Passkey.ID, r.PRF)
	case "unlock", "recover", "passkey-unlock":
		h, raw, err := r.Vault.verified()
		if err != nil {
			return nil, err
		}
		secret := []byte(r.Password)
		if r.Action == "recover" {
			secret = []byte(r.Code)
		}
		defer clear(secret)
		var payload []byte
		switch r.Action {
		case "recover":
			payload, err = env.OpenRecoveryVault(ctx, h, secret, raw)
		case "passkey-unlock":
			defer clear(r.PRF)
			payload, err = env.OpenPasskeyVault(ctx, h, r.Passkey, r.PRF, raw)
		default:
			payload, err = env.OpenPasswordVault(ctx, h, secret, raw)
		}
		defer clear(payload)
		if err != nil {
			if r.Action == "passkey-unlock" {
				return nil, errors.New("This passkey can’t unlock your vault in this browser. Enter your password.")
			}
			if !errors.Is(err, env.ErrVaultUnlock) {
				return nil, err
			}
			if r.Action == "recover" {
				return nil, wrongSecret("That recovery code isn’t right.")
			}
			return nil, wrongPassword
		}
		keys, err := env.ParseVaultKeys(payload)
		if err != nil {
			return nil, err
		}
		e.clear()
		e.keys = keys
		e.head = h
		e.raw = raw
		protection, err := env.PasswordVaultProtection(raw)
		if err != nil {
			return nil, err
		}
		return map[string]any{"unlocked": true, "recovery_enabled": protection.Recovery != nil}, nil
	case "password", "recovery":
		if err := e.current(r.Vault); err != nil {
			return nil, err
		}
		protection, err := env.PasswordVaultProtection(e.raw)
		if err != nil {
			return nil, err
		}
		passkeys := []env.VaultPasskey{}
		if r.Action == "password" {
			secret := []byte(r.Password)
			defer clear(secret)
			protection, err = env.ReplaceVaultPassword(ctx, e.head, protection, secret)
			if err == nil && r.EnableRecovery { // recover: new password and new code in one vault version, as `pb env recover`
				code := []byte(r.Code)
				defer clear(code)
				protection, err = env.ReplaceVaultRecovery(ctx, e.head, protection, code)
			}
			if err == nil {
				passkeys, err = env.RewrapVaultPasskeys(ctx, e.head, protection, secret, r.Passkeys)
				if refused := new(env.VaultPasskeyError); errors.As(err, &refused) {
					err = errors.New("The passkey “" + refused.Name + "” couldn’t be verified, so nothing was changed. Remove it and try again.")
				}
			}
		} else {
			code := []byte(r.Code)
			defer clear(code)
			protection, err = env.ReplaceVaultRecovery(ctx, e.head, protection, code)
		}
		if err != nil {
			return nil, err
		}
		h := e.head
		h.Generation++
		h.ID = env.DocumentID{}
		out, err := e.stage(ctx, h, e.head.ID, protection, e.keys)
		if err != nil {
			return nil, err
		}
		out.(map[string]any)["passkeys"] = passkeys
		return out, nil
	case "host-layer":
		return e.hostLayer(ctx, r)
	case "team-create", "team-grant", "team-accept", "team-rotate":
		return e.teamOperation(ctx, r)
	case "recording-key-create", "recording-key-grant", "recording-key-rotate", "recording-key-reset", "recording-open", "recording-segment", "recording-close", "recording-names-open", "recording-name-seal",
		"recording-share-create", "recording-share-secret", "recording-share-open":
		return e.recordingOperation(r)
	case "stored-names":
		return e.storedNames(ctx, r)
	}
	return nil, env.ErrInvalid
}
