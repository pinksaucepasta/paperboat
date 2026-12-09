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
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

// sshKeysState serializes OpSSHAuthorizedKeys (read record, write files, write record) and holds the server's JWKS,
// built at first use. identity is the enrolled machine (nil: the host child's answer, enrolledIdentity).
type sshKeysState struct {
	mu       sync.Mutex
	keys     auth.KeySource
	identity func(context.Context) (localapi.LocalIdentity, error)
}

// errNoSSHKeys answers OpSSHAuthorizedKeys where the system's sshd reads the user's own files (Unix).
var errNoSSHKeys = errors.New("unavailable: this system's SSH server reads the login user's own authorized keys")

// The server's JWKS and the newest CA set written, both SYSTEM/root-only.
func caSetJWKSFile() string { return filepath.Join(statedir.RootDir(), "ssh-ca-set", "jwks.json") }
func caSetAppliedFile() string {
	return filepath.Join(statedir.RootDir(), "ssh-ca-set", "applied.json")
}

// SSHAuthorizedKeys is OpSSHAuthorizedKeys: on Windows PaperboatSshd's authorized keys, which only SYSTEM and
// Administrators may write (supervisor.SSHKeys). The login user sends the set, so only one the server signed for the
// machine and installation the host child is enrolled as, not older than the last one written, reaches the files; an
// empty set removes every managed CA (trusting nothing needs no proof).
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
	claims, record, err := d.verifiedCASet(ctx, args.Signed)
	if err != nil {
		return err
	}
	if _, err := writer.ReconcileSSHAuthorizedKeys(ctx, claims.Keys, claims.Principal, claims.RevokedKeyIDs); err != nil {
		return err
	}
	next, changed := record.Next(claims)
	if !changed {
		return nil
	}
	data, err := json.Marshal(next)
	if err == nil {
		err = statedir.WriteRootFile(caSetAppliedFile(), data)
	}
	if err != nil {
		return fmt.Errorf("record the applied managed SSH CA set: %w", err)
	}
	return nil
}

func (d *paperboatd) verifiedCASet(ctx context.Context, token string) (wire.CASetClaims, auth.CASetRecord, error) {
	identity, err := d.enrolledIdentity(ctx)
	if err != nil {
		return wire.CASetClaims{}, auth.CASetRecord{}, err
	}
	if d.sshKeys.keys == nil {
		keys, err := hostruntime.ServerKeys(d.current().ControlURL, caSetJWKSFile())
		if err != nil {
			return wire.CASetClaims{}, auth.CASetRecord{}, fmt.Errorf("managed SSH: load the server's signing keys: %w", err)
		}
		d.sshKeys.keys = keys
	}
	data, err := statedir.ReadRootFile(caSetAppliedFile(), 4<<10)
	if errors.Is(err, os.ErrNotExist) {
		data, err = nil, nil
	}
	if err != nil {
		return wire.CASetClaims{}, auth.CASetRecord{}, fmt.Errorf("read the applied managed SSH CA set: %w", err)
	}
	record, err := auth.ParseCASetRecord(data)
	if err != nil {
		return wire.CASetClaims{}, auth.CASetRecord{}, fmt.Errorf("%w: an administrator can remove %s", err, caSetAppliedFile())
	}
	claims, err := auth.VerifiedCASet(ctx, d.sshKeys.keys, token, identity.MachineID, identity.Generation, record.LastVersion(identity.MachineID), d.now())
	return claims, record, err
}

// enrolledIdentity is the machine and installation the host child is enrolled as. The host child sends the set while
// it may still be starting, so this waits (within ctx) for its work socket.
func (d *paperboatd) enrolledIdentity(ctx context.Context) (localapi.LocalIdentity, error) {
	if d.sshKeys.identity != nil {
		return d.sshKeys.identity(ctx)
	}
	if !d.waitHostReady(ctx) {
		return localapi.LocalIdentity{}, errHostNotReady
	}
	identity, err := d.hostIdentity(ctx)
	if err == nil && (identity.MachineID == "" || identity.Generation == 0) {
		err = errors.New("managed SSH: this computer is not enrolled")
	}
	return identity, err
}
