package main

import (
	"errors"

	env "github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/recording"
	wire "github.com/pinksaucepasta/paperboat/shared/recording"
)

// Team session recordings: the team recording key is made, shared and opened only inside this worker.
// Its private halves never leave it; the page gets public keys, sealed copies and decrypted text.

type recordingViewer struct {
	AccountID        string `json:"account_id"`
	SharingPublicKey string `json:"sharing_public_key"`
}

type recordingGrant struct {
	AccountID        string `json:"account_id"`
	SharingPublicKey string `json:"sharing_public_key"`
	Sealed           string `json:"sealed"`
}

type recordingSealed struct {
	Generation int64  `json:"generation"`
	Sealed     string `json:"sealed"`
}

type recordingLink struct {
	Generation     int64  `json:"generation"`
	SealedPrevious string `json:"sealed_previous"`
}

var errRecordingLocked = errors.New("Unlock ENV to use recordings.")

// maxRecordingViewers bounds one grant request; maxRecordingHandles the replays open at once.
const (
	maxRecordingViewers = 512
	maxRecordingHandles = 8
)

func (e *engine) recordingOperation(r request) (any, error) {
	switch r.Action {
	case "recording-key-create":
		return e.recordingKeyCreate(r)
	case "recording-key-grant":
		return e.recordingKeyGrant(r)
	case "recording-key-rotate":
		return e.recordingKeyRotate(r)
	case "recording-key-reset":
		return e.recordingKeyReset(r)
	case "recording-open":
		return e.recordingOpen(r)
	case "recording-segment":
		reader := e.recordings[r.Handle]
		file, err := decode(r.File)
		if reader == nil || err != nil || len(file) == 0 || len(file) > recording.MaxSegmentFile {
			return nil, env.ErrInvalid
		}
		text, err := reader.Open(file)
		if err != nil {
			return nil, errors.New("A recording segment failed verification.")
		}
		return map[string]any{"text": string(text), "final": reader.Final()}, nil
	case "recording-names-open":
		return e.recordingNamesOpen(r)
	case "recording-name-seal":
		return e.recordingNameSeal(r)
	case "recording-share-create":
		return e.recordingShareCreate(r)
	case "recording-share-secret":
		return e.recordingShareSecret(r)
	case "recording-share-open":
		return e.recordingShareOpen(r)
	case "recording-close":
		if reader := e.recordings[r.Handle]; reader != nil {
			reader.Close()
			delete(e.recordings, r.Handle)
		}
		return map[string]bool{"closed": true}, nil
	}
	return nil, env.ErrInvalid
}

// recordingKeyCreate makes generation 1 of a team's recording key and seals its bundle to every viewer.
func (e *engine) recordingKeyCreate(r request) (any, error) {
	if r.TeamID == "" || len(r.Viewers) == 0 || len(r.Viewers) > maxRecordingViewers {
		return nil, env.ErrInvalid
	}
	viewers, err := wireViewers(r.Viewers)
	if err != nil {
		return nil, err
	}
	made, err := recording.CreateKey(r.TeamID, viewers)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"key":    map[string]any{"generation": 1, "public_key": encoded(made.Key.PublicKey), "signing_public_key": encoded(made.Key.SigningPublicKey)},
		"grants": encodedGrants(made.Grants),
	}, nil
}

func wireViewers(in []recordingViewer) ([]wire.Viewer, error) {
	viewers := make([]wire.Viewer, 0, len(in))
	for _, viewer := range in {
		public, err := decode(viewer.SharingPublicKey)
		if err != nil || viewer.AccountID == "" {
			return nil, env.ErrInvalid
		}
		viewers = append(viewers, wire.Viewer{AccountID: viewer.AccountID, SharingPublicKey: public})
	}
	return viewers, nil
}

func encodedGrants(in []wire.Grant) []recordingGrant {
	grants := make([]recordingGrant, len(in))
	for i, grant := range in {
		grants[i] = recordingGrant{AccountID: grant.AccountID, SharingPublicKey: encoded(grant.SharingPublicKey), Sealed: encoded(grant.Sealed)}
	}
	return grants
}

// recordingKeyGrant opens this account's copy and seals the same generation for pending viewers.
func (e *engine) recordingKeyGrant(r request) (any, error) {
	if len(e.raw) == 0 {
		return nil, errRecordingLocked
	}
	sealed, err := decode(r.Sealed)
	if err != nil || r.TeamID == "" || r.Generation < 1 || len(r.Viewers) == 0 || len(r.Viewers) > maxRecordingViewers {
		return nil, env.ErrInvalid
	}
	bundle, err := recording.OpenBundle(e.keys.SharingPrivate, r.TeamID, r.Generation, sealed)
	if err != nil {
		return nil, errors.New("This browser's ENV keys cannot open the team recording key.")
	}
	defer clear(bundle.Private)
	defer clear(bundle.Signing)
	grants, err := sealRecordingGrants(r.TeamID, r.Generation, bundle, r.Viewers)
	if err != nil {
		return nil, err
	}
	return map[string]any{"grants": grants}, nil
}

// recordingKeyRotate replaces the team's recording key: this account opens its copy of the current generation,
// makes generation+1, signs it with the current signing key (the only thing machines accept it for), seals the old
// bundle to the new key (so older recordings stay readable) and the new bundle to every viewer. The private halves
// never leave the worker.
func (e *engine) recordingKeyRotate(r request) (any, error) {
	if len(e.raw) == 0 {
		return nil, errRecordingLocked
	}
	sealed, err := decode(r.Sealed)
	if err != nil || r.TeamID == "" || r.Generation < 1 || len(r.Viewers) == 0 || len(r.Viewers) > maxRecordingViewers {
		return nil, env.ErrInvalid
	}
	old, err := recording.OpenBundle(e.keys.SharingPrivate, r.TeamID, r.Generation, sealed)
	if err != nil {
		return nil, errors.New("This browser's ENV keys cannot open the team recording key.")
	}
	defer clear(old.Private)
	defer clear(old.Signing)
	resetPublic, err := decodeOptional(r.ResetPublicKey)
	if err != nil {
		return nil, env.ErrInvalid
	}
	rotation, err := recording.Rotate(r.TeamID, r.Generation, old, resetPublic)
	if err != nil {
		return nil, err
	}
	defer clear(rotation.Bundle.Private)
	defer clear(rotation.Bundle.Signing)
	grants, err := sealRecordingGrants(r.TeamID, r.Generation+1, rotation.Bundle, r.Viewers)
	if err != nil {
		return nil, err
	}
	return map[string]any{
		"key":             map[string]any{"generation": r.Generation + 1, "public_key": encoded(rotation.PublicKey), "signing_public_key": encoded(rotation.SigningPublicKey), "reset_public_key": encoded(rotation.ResetPublicKey), "rotation_signature": encoded(rotation.RotationSignature)},
		"sealed_previous": encoded(rotation.SealedPrevious),
		"grants":          grants,
	}, nil
}

// recordingKeyReset replaces a recording key nobody holds: this account's ENV writer key, the identity the ENV
// team-vault reset is signed with, signs the next generation (only the team owner's key matches the reset key the
// recording key pinned), and the new bundle is sealed to every viewer. There is no previous bundle: recordings made
// before become unreadable for everyone. The private halves never leave the worker.
func (e *engine) recordingKeyReset(r request) (any, error) {
	if len(e.raw) == 0 {
		return nil, errRecordingLocked
	}
	resetPublic, err := decode(r.ResetPublicKey)
	if err != nil || r.TeamID == "" || r.Generation < 1 || len(r.Viewers) == 0 || len(r.Viewers) > maxRecordingViewers {
		return nil, env.ErrInvalid
	}
	viewers, err := wireViewers(r.Viewers)
	if err != nil {
		return nil, err
	}
	request, err := recording.ResetKey(e.keys.WriterSeed, r.TeamID, wire.KeyState{Key: &wire.Key{Generation: r.Generation, ResetPublicKey: resetPublic}, Viewers: viewers})
	if errors.Is(err, recording.ErrNotResetAuthority) {
		return nil, errors.New("Only the team owner's ENV key can reset the recording key.")
	}
	if err != nil {
		return nil, err
	}
	key := request.Key
	return map[string]any{
		"key":    map[string]any{"generation": key.Generation, "public_key": encoded(key.PublicKey), "signing_public_key": encoded(key.SigningPublicKey), "reset_public_key": encoded(key.ResetPublicKey), "reset_signature": encoded(key.ResetSignature)},
		"grants": encodedGrants(request.Grants),
	}, nil
}

// decodeOptional decodes a byte field that may be empty.
func decodeOptional(value string) ([]byte, error) {
	if value == "" {
		return nil, nil
	}
	return decode(value)
}

func sealRecordingGrants(teamID string, generation int64, bundle recording.Bundle, viewers []recordingViewer) ([]recordingGrant, error) {
	grants := make([]recordingGrant, 0, len(viewers))
	for _, viewer := range viewers {
		public, err := decode(viewer.SharingPublicKey)
		if err != nil || viewer.AccountID == "" {
			return nil, env.ErrInvalid
		}
		sealed, err := recording.SealBundle(public, teamID, generation, bundle)
		if err != nil {
			return nil, err
		}
		grants = append(grants, recordingGrant{AccountID: viewer.AccountID, SharingPublicKey: viewer.SharingPublicKey, Sealed: encoded(sealed)})
	}
	return grants, nil
}

// recordingKey opens the team recording key generation that sealed one recording, from the viewer's copy and chain.
func (e *engine) recordingKey(r request) ([]byte, error) {
	if len(e.raw) == 0 {
		return nil, errRecordingLocked
	}
	if r.ViewerKey == nil || r.TeamID == "" || r.RecordingID == "" || r.KeyGeneration < 1 || len(r.Chain) > 1024 {
		return nil, env.ErrInvalid
	}
	sealed, err := decode(r.ViewerKey.Sealed)
	if err != nil {
		return nil, env.ErrInvalid
	}
	chain := make([]recording.ChainLink, len(r.Chain))
	for i, link := range r.Chain {
		if chain[i].SealedPrevious, err = decode(link.SealedPrevious); err != nil {
			return nil, env.ErrInvalid
		}
		chain[i].Generation = link.Generation
	}
	teamKey, err := recording.OpenRecordingKey(e.keys.SharingPrivate, r.TeamID, r.ViewerKey.Generation, sealed, chain, r.KeyGeneration)
	if err != nil {
		return nil, errors.New("This browser's ENV keys cannot open this recording.")
	}
	return teamKey, nil
}

// recordingNamesOpen opens what a recording is called and what ran in it; the team key is dropped at once.
func (e *engine) recordingNamesOpen(r request) (any, error) {
	teamKey, err := e.recordingKey(r)
	if err != nil {
		return nil, err
	}
	defer clear(teamKey)
	return openNames(teamKey, r)
}

func openNames(teamKey []byte, r request) (map[string]string, error) {
	name, err := decodeOptional(r.NameSealed)
	if err != nil {
		return nil, env.ErrInvalid
	}
	command, err := decodeOptional(r.CommandSealed)
	if err != nil {
		return nil, env.ErrInvalid
	}
	out := map[string]string{}
	if len(name) > 0 {
		if out["name"], err = recording.OpenName(teamKey, r.RecordingID, r.KeyGeneration, name); err != nil {
			return nil, errors.New("This recording's name failed verification.")
		}
	}
	if len(command) > 0 {
		if out["command"], err = recording.OpenCommand(teamKey, r.RecordingID, r.KeyGeneration, command); err != nil {
			return nil, errors.New("This recording's command line failed verification.")
		}
	}
	return out, nil
}

// recordingNameSeal seals a new name to the recording's own key generation, and for its share when it has one.
func (e *engine) recordingNameSeal(r request) (any, error) {
	teamKey, err := e.recordingKey(r)
	if err != nil {
		return nil, err
	}
	defer clear(teamKey)
	public, err := recording.PublicKey(teamKey)
	if err != nil {
		return nil, err
	}
	sealed, err := recording.SealName(public, r.RecordingID, r.KeyGeneration, r.Name)
	if err != nil {
		return nil, errors.New("A name is one line of up to 256 bytes.")
	}
	out := map[string]string{"name_sealed": encoded(sealed)}
	if r.SecretSealed != "" {
		secret, err := openShareSecret(teamKey, r)
		if err != nil {
			return nil, err
		}
		shared, err := recording.SealShareName(secret, r.RecordingID, r.KeyGeneration, r.Name)
		if err != nil {
			return nil, err
		}
		out["share_name_sealed"] = encoded(shared)
	}
	return out, nil
}

// recordingOpen opens the key generation that sealed one recording and keeps a reader for its segments.
func (e *engine) recordingOpen(r request) (any, error) {
	teamKey, err := e.recordingKey(r)
	if err != nil {
		return nil, err
	}
	handle, err := e.keepReader(recording.NewReader(teamKey, r.RecordingID, r.KeyGeneration))
	if err != nil {
		return nil, err
	}
	return map[string]string{"handle": handle}, nil
}

// closeRecordings drops every open reader and its keys (lock, account change).
func (e *engine) closeRecordings() {
	for handle, reader := range e.recordings {
		reader.Close()
		delete(e.recordings, handle)
	}
}
