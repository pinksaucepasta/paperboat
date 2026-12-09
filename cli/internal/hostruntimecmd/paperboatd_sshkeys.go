package hostruntimecmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/supervisor"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// sshKeysState serializes OpSSHAuthorizedKeys (read the pin, write it, write the files) and holds the server's JWKS,
// built at first use.
type sshKeysState struct {
	mu   sync.Mutex
	keys auth.KeySource
}

// errNoSSHKeys answers OpSSHAuthorizedKeys where the system's sshd reads the user's own files (Unix).
var errNoSSHKeys = errors.New("unavailable: this system's SSH server reads the login user's own authorized keys")

// The server's JWKS and the pin of the CA sets written (auth.CASetRecord), both SYSTEM/root-only.
func caSetJWKSFile() string { return filepath.Join(statedir.RootDir(), "ssh-ca-set", "jwks.json") }
func caSetAppliedFile() string {
	return filepath.Join(statedir.RootDir(), "ssh-ca-set", "applied.json")
}

// SSHAuthorizedKeys is OpSSHAuthorizedKeys: on Windows PaperboatSshd's authorized keys, which only SYSTEM and
// Administrators may write (supervisor.SSHKeys). The login user sends the set and also controls the host child, so
// nothing it says names the machine: the first set the server signed pins its machine and installation generation in
// root\ (auth.CASetRecord), and after that only that machine's sets, at no lower generation and no older version, reach
// the files. An empty set removes every managed CA (trusting nothing needs no proof).
func (d *paperboatd) SSHAuthorizedKeys(ctx context.Context, args adminapi.SSHAuthorizedKeysArgs) error {
	if err := args.Validate(); err != nil {
		return paperboatdRefusal(err.Error())
	}
	writer, ok := d.platform.(supervisor.SSHKeys)
	if !ok {
		return errNoSSHKeys
	}
	d.sshKeys.mu.Lock()
	defer d.sshKeys.mu.Unlock()
	if args.Signed == "" {
		_, err := writer.ReconcileSSHAuthorizedKeys(ctx, nil, "", nil)
		return err
	}
	claims, err := d.acceptCASet(ctx, args.Signed)
	if err != nil {
		return err
	}
	_, err = writer.ReconcileSSHAuthorizedKeys(ctx, claims.Keys, claims.Principal, claims.RevokedKeyIDs)
	return err
}

// acceptCASet verifies token against the root\ pin and moves the pin to it before the files are written: a failed
// write then leaves the floor at this set, which the same version passes again.
func (d *paperboatd) acceptCASet(ctx context.Context, token string) (wire.CASetClaims, error) {
	if d.sshKeys.keys == nil {
		keys, err := hostruntime.ServerKeys(d.current().ControlURL, caSetJWKSFile())
		if err != nil {
			return wire.CASetClaims{}, fmt.Errorf("managed SSH: load the server's signing keys: %w", err)
		}
		d.sshKeys.keys = keys
	}
	data, err := statedir.ReadRootFile(caSetAppliedFile(), 4<<10)
	if errors.Is(err, os.ErrNotExist) {
		data, err = nil, nil
	}
	if err != nil {
		return wire.CASetClaims{}, fmt.Errorf("read the managed SSH CA set pin: %w", err)
	}
	pin, err := auth.ParseCASetRecord(data)
	if err != nil {
		return wire.CASetClaims{}, fmt.Errorf("%w: an administrator can remove %s", err, caSetAppliedFile())
	}
	claims, err := auth.VerifiedCASet(ctx, d.sshKeys.keys, token, pin, d.now())
	if err != nil {
		return wire.CASetClaims{}, err
	}
	if next, changed := pin.Next(claims); changed {
		data, err := json.Marshal(next)
		if err == nil {
			err = statedir.WriteRootFile(caSetAppliedFile(), data)
		}
		if err != nil {
			return wire.CASetClaims{}, fmt.Errorf("record the managed SSH CA set pin: %w", err)
		}
	}
	return claims, nil
}

// clearCASetPin lets the next login user's first signed set pin the machine again (set-user, an administrator's op).
func clearCASetPin() error {
	if err := os.Remove(caSetAppliedFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("clear the managed SSH CA set pin: %w", err)
	}
	return nil
}
