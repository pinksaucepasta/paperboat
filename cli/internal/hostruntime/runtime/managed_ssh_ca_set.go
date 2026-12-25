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
	"github.com/pinksaucepasta/paperboat/cli/internal/filelock"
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
	// policyOn is whether the machine's newest policy has SSH on (nil: yes).
	policyOn func() bool
}

var errManagedSSHTurnedOff = errors.New("managed SSH was turned off")

func (s *managedSSHCASets) on() bool { return s.policyOn == nil || s.policyOn() }

// lock is held by a worker while it changes the record or the key file: all workers of a machine share both.
func (s *managedSSHCASets) lock(ctx context.Context) (func() error, error) {
	if err := os.MkdirAll(filepath.Dir(s.recordPath), 0o700); err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	return filelock.Lock(ctx, s.recordPath+".lock")
}

// removeWhileOff runs remove, which deletes the managed keys after SSH was turned off. A late one deletes nothing: with SSH
// on again the file holds the keys the newest worker wrote.
func (s *managedSSHCASets) removeWhileOff(ctx context.Context, remove func() error) error {
	return s.replace(ctx, nil, func() error {
		if s.on() {
			return nil
		}
		return remove()
	})
}

// replace runs write, which makes set the managed keys (nil: removes them), unless another worker recorded a newer set or
// SSH is off by now. A removal goes on without the lock: a stuck worker must not keep keys that were taken away.
func (s *managedSSHCASets) replace(ctx context.Context, set *managedSSHCASet, write func() error) error {
	release, err := s.lock(ctx)
	if err == nil {
		defer func() { _ = release() }()
	}
	if set == nil {
		return write()
	}
	if err != nil {
		return fmt.Errorf("lock the managed SSH keys: %w", err)
	}
	if !s.on() {
		return errManagedSSHTurnedOff
	}
	record, err := s.record()
	if err != nil {
		return err
	}
	if record.MachineID == set.MachineID && set.Version < record.Version {
		return auth.ErrCASetStale
	}
	return write()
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
	release, err := s.lock(ctx)
	if err != nil {
		return nil, fmt.Errorf("lock the managed SSH keys: %w", err)
	}
	defer func() { _ = release() }()
	if record, err = s.record(); err != nil {
		return nil, err
	}
	if record.MachineID == claims.MachineID && claims.Version < record.Version {
		return nil, auth.ErrCASetStale // another worker recorded a newer set since
	}
	if next, changed := record.Next(claims); changed {
		data, err := json.Marshal(next)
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
