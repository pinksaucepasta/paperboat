package main

import (
	"context"
	"errors"

	env "github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/storedmanifest"
	wire "github.com/pinksaucepasta/paperboat/shared/storedfiles"
)

// storedManifest is one stored team-inbox request whose file names this account may read: the sealed list and
// digest from the request, the grant and the source machine's identity key from the grant lookup (standard base64).
type storedManifest struct {
	RequestID      string `json:"request_id"`
	ManifestDigest string `json:"manifest_digest"`
	SealedManifest []byte `json:"sealed_manifest"`
	Grant          []byte `json:"grant"`
	WriterPublic   []byte `json:"writer_public"`
}

// maxStoredManifests bounds one request: a request list page is at most 200 rows.
const maxStoredManifests = 200

// storedNames opens each grant with this vault's sharing key (it carries Km, never the content key) and returns
// the file names of every manifest that verifies. One that does not stays out, so its row keeps "Encrypted file".
func (e *engine) storedNames(ctx context.Context, r request) (any, error) {
	if len(e.raw) == 0 {
		return nil, errors.New("Unlock ENV to see the names of stored files.")
	}
	if len(r.StoredManifests) > maxStoredManifests {
		return nil, env.ErrInvalid
	}
	names := map[string][]wire.File{}
	for _, m := range r.StoredManifests {
		km, err := env.OpenStoredManifestGrant(ctx, m.Grant, m.WriterPublic, e.keys.SharingPrivate, m.RequestID, m.ManifestDigest, e.head.AccountID)
		if err != nil {
			if ctx.Err() != nil {
				return nil, ctx.Err()
			}
			continue
		}
		files, err := storedmanifest.OpenManifestWithKey(m.RequestID, m.ManifestDigest, m.SealedManifest, km)
		clear(km)
		if err == nil {
			names[m.RequestID] = files
		}
	}
	return map[string]any{"names": names}, nil
}
