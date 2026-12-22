// Package sendlist seals the file list of a send before Paperboat's servers hear of it: they get the number of files and
// the total size, and for a teammate a list only the two machines of the send can open.
package sendlist

import (
	"context"
	"crypto/rand"
	"fmt"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/cli/internal/storedmanifest"
)

// Signer is who sends: a machine's identity, or a key an app made for this send.
type Signer struct {
	Public []byte
	Sign   func([]byte) []byte
}

// Count fills what every send tells the server.
func Count(request *api.SendPrepareRequest, files []api.TeamInboxFile) {
	request.FileCount, request.TotalBytes = len(files), 0
	for _, file := range files {
		request.TotalBytes += file.Size
	}
}

// Seal fills request with the list sealed under a fresh key, and that key sealed to each machine in hosts. It returns
// the key, which also seals the parts of a stored send, and the digest the server must answer with.
func Seal(ctx context.Context, request *api.SendPrepareRequest, files []api.TeamInboxFile, hosts map[string][]byte, from Signer) (key []byte, digest string, err error) {
	Count(request, files)
	key = make([]byte, 32)
	if _, err := rand.Read(key); err != nil {
		return nil, "", err
	}
	defer func() {
		if err != nil {
			clear(key)
			key = nil
		}
	}()
	sealed, digest, err := storedmanifest.SealManifest(request.RequestID, files, key)
	if err != nil {
		return nil, "", fmt.Errorf("seal the file list: %w", err)
	}
	request.SealedManifest, request.WriterPublic, request.SealedKeys = sealed, from.Public, make(map[string][]byte, len(hosts))
	for machine, public := range hosts {
		claims := environmente2ee.StoredFileClaims{RequestID: request.RequestID, ManifestDigest: digest, MachineID: machine, HostPublic: public, WriterPublic: from.Public}
		if request.SealedKeys[machine], err = environmente2ee.SealStoredFileKey(ctx, claims, key, from.Sign); err != nil {
			return nil, "", fmt.Errorf("seal the file list for a machine: %w", err)
		}
	}
	return key, digest, nil
}
