package runtime

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	runtimeidentity "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/identity"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// managedSSHCASet is a verified CA set and the token it came in: on Windows paperboatd writes the files and verifies
// the token again itself.
type managedSSHCASet struct {
	wire.CASetClaims
	signed string
}

// managedSSHCASetKeys is the server's JWKS (auth.JWKSCache); Refresh fetches a key the cache does not know yet.
type managedSSHCASetKeys interface {
	wire.KeyLookup
	Refresh(context.Context) error
}

// managedSSHCASets verifies the server-signed CA set before the host child uses any of it, and keeps the newest
// version it applied, so a replayed older set (a revoked key back, an emptied revocation list) is refused.
type managedSSHCASets struct {
	keys        managedSSHCASetKeys
	versionPath string // the login user's state dir: authorization/managed-ssh-ca-set-version
	now         func() time.Time
}

func newManagedSSHCASets(keys managedSSHCASetKeys, stateRoot string) *managedSSHCASets {
	return &managedSSHCASets{keys: keys, versionPath: filepath.Join(stateRoot, "authorization", "managed-ssh-ca-set-version"), now: time.Now}
}

// verify returns signed's claims when the server signed it for this machine and installation generation, it is
// unexpired and not older than the last applied set. A signing key the cache does not know is fetched once (rotation);
// a failed fetch is returned with the refusal, so an unreachable server keeps the last keys (retryable).
func (s *managedSSHCASets) verify(ctx context.Context, signed string, registration runtimeidentity.Registration) (*managedSSHCASet, error) {
	if s == nil || s.keys == nil {
		return nil, ErrProductionInvalid
	}
	applied, err := s.applied()
	if err != nil {
		return nil, err
	}
	opts := wire.VerifyOptions{MachineID: registration.MachineID, MachineGeneration: uint64(registration.InstallationGeneration), MinVersion: applied, Now: s.now()}
	claims, err := wire.Verify(ctx, signed, s.keys, opts)
	if errors.Is(err, wire.ErrBadSignature) {
		if refreshErr := s.keys.Refresh(ctx); refreshErr != nil {
			return nil, errors.Join(err, refreshErr)
		}
		claims, err = wire.Verify(ctx, signed, s.keys, opts)
	}
	if err != nil {
		return nil, err
	}
	return &managedSSHCASet{CASetClaims: claims, signed: signed}, nil
}

// record keeps version as the newest applied, once the set is in force.
func (s *managedSSHCASets) record(version uint64) error {
	applied, err := s.applied()
	if err != nil || version <= applied {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(s.versionPath), 0o700); err != nil {
		return fmt.Errorf("record the managed SSH CA set version: %w", err)
	}
	if err := atomicfile.Write(s.versionPath, []byte(strconv.FormatUint(version, 10)+"\n"), atomicfile.CurrentOwnerOptions(0o600)); err != nil {
		return fmt.Errorf("record the managed SSH CA set version: %w", err)
	}
	return nil
}

func (s *managedSSHCASets) applied() (uint64, error) {
	body, err := os.ReadFile(s.versionPath)
	if errors.Is(err, os.ErrNotExist) {
		return 0, nil
	}
	if err != nil {
		return 0, fmt.Errorf("read the managed SSH CA set version: %w", err)
	}
	version, err := strconv.ParseUint(strings.TrimSpace(string(body)), 10, 64)
	if err != nil {
		return 0, fmt.Errorf("the managed SSH CA set version in %s is damaged; remove it to accept the server's current set", s.versionPath)
	}
	return version, nil
}
