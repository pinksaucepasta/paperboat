package runtime

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	runtimeidentity "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// managedSSHCASet is a verified CA set and the token it came in: on Windows paperboatd writes the files and verifies
// the token again itself.
type managedSSHCASet struct {
	wire.CASetClaims
	signed string
	// bridgeOnly: the line trusting these CAs accepts only the bridge's own source addresses (managedssh.Host.BridgeOnly).
	bridgeOnly bool
}

// managedSSHCASets verifies the server-signed CA set before the host child uses any of it (auth.VerifiedCASet with
// the server JWKS the host child caches) and keeps the newest set it applied in the login user's state dir.
type managedSSHCASets struct {
	keys       auth.KeySource
	recordPath string
	now        func() time.Time
}

func newManagedSSHCASets(keys auth.KeySource, stateRoot string) *managedSSHCASets {
	return &managedSSHCASets{keys: keys, recordPath: filepath.Join(stateRoot, "authorization", "managed-ssh-ca-set.json"), now: time.Now}
}

// accept verifies signed for this registration and records it as applied before the caller writes its files (a failed
// write then leaves the floor at this set; the same version passes again). A record of another machine (re-enrolled
// host child) does not bind: the host child's own registration is the pin here.
func (s *managedSSHCASets) accept(ctx context.Context, signed string, registration runtimeidentity.Registration) (*managedSSHCASet, error) {
	if s == nil || s.keys == nil {
		return nil, ErrProductionInvalid
	}
	record, err := s.record()
	if err != nil {
		return nil, err
	}
	pin := auth.CASetRecord{MachineID: registration.MachineID, Generation: uint64(registration.InstallationGeneration)}
	if record.MachineID == pin.MachineID {
		pin.Generation, pin.Version = max(pin.Generation, record.Generation), record.Version
	}
	claims, err := auth.VerifiedCASet(ctx, s.keys, signed, pin, s.now())
	if err != nil {
		return nil, err
	}
	if next, changed := record.Next(claims); changed {
		data, err := json.Marshal(next)
		if err == nil {
			err = os.MkdirAll(filepath.Dir(s.recordPath), 0o700)
		}
		if err == nil {
			err = atomicfile.Write(s.recordPath, data, atomicfile.CurrentOwnerOptions(0o600))
		}
		if err != nil {
			return nil, fmt.Errorf("record the applied managed SSH CA set: %w", err)
		}
	}
	return &managedSSHCASet{CASetClaims: claims, signed: signed}, nil
}

func (s *managedSSHCASets) record() (auth.CASetRecord, error) {
	data, err := os.ReadFile(s.recordPath)
	if errors.Is(err, os.ErrNotExist) {
		data, err = nil, nil
	}
	if err != nil {
		return auth.CASetRecord{}, fmt.Errorf("read the applied managed SSH CA set: %w", err)
	}
	record, err := auth.ParseCASetRecord(data)
	if err != nil {
		return auth.CASetRecord{}, fmt.Errorf("%w: remove %s to accept the server's current set", err, s.recordPath)
	}
	return record, nil
}
