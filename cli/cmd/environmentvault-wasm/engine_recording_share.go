package main

import (
	"crypto/rand"
	"encoding/hex"
	"errors"

	env "github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/recording"
)

// recordingShareCreate makes the link of a recording's share: its secret for the link, and what the server stores.
func (e *engine) recordingShareCreate(r request) (any, error) {
	keySealed, err := decode(r.KeySealed)
	if err != nil {
		return nil, env.ErrInvalid
	}
	teamKey, err := e.recordingKey(r)
	if err != nil {
		return nil, err
	}
	defer clear(teamKey)
	names, err := openNames(teamKey, r)
	if err != nil {
		return nil, err
	}
	secret, keys, err := recording.NewShare(teamKey, r.RecordingID, r.KeyGeneration, keySealed, recording.ShareName(names["name"], names["command"]))
	if err != nil {
		return nil, errors.New("This recording's key failed verification, so it cannot be shared.")
	}
	out := map[string]string{"secret": recording.EncodeShareSecret(secret), "secret_sealed": encoded(keys.SecretSealed), "key_sealed": encoded(keys.KeySealed)}
	if keys.NameSealed != nil {
		out["name_sealed"] = encoded(keys.NameSealed)
	}
	return out, nil
}

// recordingShareSecret opens the secret of a live share's link, for whoever may replay the recording.
func (e *engine) recordingShareSecret(r request) (any, error) {
	teamKey, err := e.recordingKey(r)
	if err != nil {
		return nil, err
	}
	defer clear(teamKey)
	secret, err := openShareSecret(teamKey, r)
	if err != nil {
		return nil, err
	}
	return map[string]string{"secret": recording.EncodeShareSecret(secret)}, nil
}

func openShareSecret(teamKey []byte, r request) ([]byte, error) {
	sealed, err := decode(r.SecretSealed)
	if err != nil {
		return nil, env.ErrInvalid
	}
	secret, err := recording.OpenShareSecret(teamKey, r.RecordingID, r.KeyGeneration, sealed)
	if err != nil {
		return nil, errors.New("This share's link failed verification. Stop sharing, then share again.")
	}
	return secret, nil
}

// recordingShareOpen is a visitor's side: the link's secret opens the name and a reader of the one recording. It needs
// no vault.
func (e *engine) recordingShareOpen(r request) (any, error) {
	secret, err := decode(r.Secret)
	if err != nil {
		return nil, errBrokenShareLink
	}
	keySealed, err := decode(r.KeySealed)
	if err != nil {
		return nil, env.ErrInvalid
	}
	nameSealed, err := decodeOptional(r.NameSealed)
	if err != nil {
		return nil, env.ErrInvalid
	}
	name := ""
	if len(nameSealed) > 0 {
		if name, err = recording.OpenShareName(secret, r.RecordingID, r.KeyGeneration, nameSealed); err != nil {
			return nil, errBrokenShareLink
		}
	}
	reader, err := recording.NewShareReader(secret, r.RecordingID, r.KeyGeneration, keySealed)
	if err != nil {
		return nil, errBrokenShareLink
	}
	handle, err := e.keepReader(reader)
	if err != nil {
		return nil, err
	}
	return map[string]string{"handle": handle, "name": name}, nil
}

var errBrokenShareLink = errors.New("This link is incomplete. Ask for it again, and open all of it.")

// keepReader holds an open recording for its segments.
func (e *engine) keepReader(reader *recording.Reader) (string, error) {
	id := make([]byte, 16)
	if len(e.recordings) >= maxRecordingHandles {
		reader.Close()
		return "", errors.New("Too many recordings are open. Close one first.")
	}
	if _, err := rand.Read(id); err != nil {
		reader.Close()
		return "", err
	}
	if e.recordings == nil {
		e.recordings = map[string]*recording.Reader{}
	}
	handle := hex.EncodeToString(id)
	e.recordings[handle] = reader
	return handle, nil
}
