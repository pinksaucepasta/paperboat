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
// nothing it says names the machine: only sets the server signed for the machine an administrator bound in root\
// (BindMachine), at no lower generation and no older version, reach the files. An empty set removes every managed CA
// (trusting nothing needs no proof).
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
	pin, err := readCASetPin()
	if err != nil {
		return wire.CASetClaims{}, err
	}
	claims, err := auth.VerifiedCASet(ctx, d.sshKeys.keys, token, pin, d.now())
	if pin.MachineID == "" {
		err = errCASetUnbound
	}
	if err != nil {
		// The sender is the login user's host child: a refusal may be an attack, so the service keeps a record.
		fmt.Fprintf(d.stderr, "paperboatd: refused a managed SSH CA set (bound machine %q generation %d version %d): %v\n",
			pin.MachineID, pin.Generation, pin.Version, err)
		return wire.CASetClaims{}, err
	}
	if next, changed := pin.Next(claims); changed {
		if err := writeCASetPin(next); err != nil {
			return wire.CASetClaims{}, err
		}
	}
	return claims, nil
}

// errCASetUnbound: no administrator bound this computer's machine yet (or set-user cleared it).
var errCASetUnbound = errors.New("managed SSH: an administrator has not confirmed which machine this computer is; " +
	"pair it again with pb pair (it asks for administrator approval)")

// BindMachine is OpBindMachine (administrators only): the elevated pair names the machine this computer enrolled as,
// so PaperboatSshd trusts only that machine's signed CA sets. The version floor stays when the machine does.
func (d *paperboatd) BindMachine(ctx context.Context, args adminapi.BindMachineArgs) error {
	if err := args.Validate(); err != nil {
		return paperboatdRefusal(err.Error())
	}
	if _, ok := d.platform.(supervisor.SSHKeys); !ok {
		return errNoSSHKeys
	}
	d.sshKeys.mu.Lock()
	defer d.sshKeys.mu.Unlock()
	pin, err := readCASetPin()
	if err != nil {
		// A damaged pin is replaced: an administrator is naming the machine now.
		pin = auth.CASetRecord{}
	}
	next := auth.CASetRecord{MachineID: args.MachineID, Generation: args.Generation}
	if pin.MachineID == args.MachineID {
		// Re-binding the same machine never lowers its floors.
		next.Generation, next.Version = max(pin.Generation, args.Generation), pin.Version
	}
	return writeCASetPin(next)
}

func readCASetPin() (auth.CASetRecord, error) {
	data, err := statedir.ReadRootFile(caSetAppliedFile(), 4<<10)
	if errors.Is(err, os.ErrNotExist) {
		data, err = nil, nil
	}
	if err != nil {
		return auth.CASetRecord{}, fmt.Errorf("read the managed SSH CA set pin: %w", err)
	}
	pin, err := auth.ParseCASetRecord(data)
	if err != nil {
		return auth.CASetRecord{}, fmt.Errorf("%w: pair this computer again with pb pair", err)
	}
	return pin, nil
}

func writeCASetPin(pin auth.CASetRecord) error {
	data, err := json.Marshal(pin)
	if err == nil {
		err = statedir.WriteRootFile(caSetAppliedFile(), data)
	}
	if err != nil {
		return fmt.Errorf("record the managed SSH CA set pin: %w", err)
	}
	return nil
}

// clearCASetPin forgets the bound machine (set-user, an administrator's op): sets are refused until the next elevated
// pair binds the new user's machine. pb reset (the login user's op) never clears it.
func clearCASetPin() error {
	if err := os.Remove(caSetAppliedFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("clear the managed SSH CA set pin: %w", err)
	}
	return nil
}
