package hostruntimecmd

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"time"

	clientapi "github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/config"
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
	// lastLog and loggedAt hold the last refusal logged: the host child repeats its set, the log does not.
	lastLog  string
	loggedAt time.Time
}

// logRefusal writes a managed-SSH refusal to the service log once per change, and again after sshKeysLogRepeat.
func (d *paperboatd) logRefusal(line string) {
	now := d.now()
	if line == d.sshKeys.lastLog && now.Sub(d.sshKeys.loggedAt) < sshKeysLogRepeat {
		return
	}
	d.sshKeys.lastLog, d.sshKeys.loggedAt = line, now
	fmt.Fprintln(d.stderr, "paperboatd:", line)
}

const sshKeysLogRepeat = time.Hour

// errNoSSHKeys answers OpSSHAuthorizedKeys where the system's sshd reads the user's own files (Unix).
var errNoSSHKeys = errors.New("unavailable: this system's SSH server reads the login user's own authorized keys")

// The server's JWKS and the pin of the CA sets written (auth.CASetRecord), both SYSTEM/root-only.
func caSetJWKSFile() string { return filepath.Join(statedir.RootDir(), "ssh-ca-set", "jwks.json") }
func caSetAppliedFile() string {
	return filepath.Join(statedir.RootDir(), "ssh-ca-set", "applied.json")
}

// SSHAuthorizedKeys is OpSSHAuthorizedKeys: on Windows PaperboatSshd's authorized keys, which only SYSTEM and
// Administrators may write (supervisor.SSHKeys). The login user sends the set and also controls the host child, so
// nothing it says names whose CAs are trusted: only sets the server signed for the owner account pinned in root\ (the
// account paperboatd itself confirmed with the server: BindOwner, pairing, recipe-bind), no older than the last one
// applied, reach the files. An empty set removes every managed
// CA (trusting nothing needs no proof).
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
	pin, err := readCASetPin()
	if err != nil {
		d.logRefusal(err.Error())
		return wire.CASetClaims{}, err
	}
	if pin.OwnerAccountID == "" {
		d.logRefusal("refused a managed SSH CA set: the login user has not signed in with pb login on this computer")
		return wire.CASetClaims{}, adminapi.ErrOwnerUntrusted
	}
	if d.sshKeys.keys == nil {
		keys, err := hostruntime.ServerKeys(d.current().ControlURL, caSetJWKSFile())
		if err != nil {
			return wire.CASetClaims{}, fmt.Errorf("managed SSH: load the server's signing keys: %w", err)
		}
		d.sshKeys.keys = keys
	}
	claims, err := auth.VerifiedCASet(ctx, d.sshKeys.keys, token, pin, d.now())
	if err != nil {
		// The sender is the login user's host child: a refusal may be an attack, so the service keeps a record.
		d.logRefusal(fmt.Sprintf("refused a managed SSH CA set (trusted account %q, last machine %q generation %d version %d): %v",
			pin.OwnerAccountID, pin.MachineID, pin.Generation, pin.Version, err))
		if errors.Is(err, auth.ErrCASetWrongOwner) {
			// The login user now signs in as another account than the pinned one (a re-pin failed): pb login fixes it.
			return wire.CASetClaims{}, adminapi.ErrOwnerUntrusted
		}
		return wire.CASetClaims{}, err
	}
	if next, changed := pin.Next(claims); changed {
		if err := writeCASetPin(next); err != nil {
			return wire.CASetClaims{}, err
		}
	}
	return claims, nil
}

// Test seams: paperboatd's own questions to the server, over its transport (the machine's network settings).
var (
	paperboatdPairingOwner = hostruntime.PairingOwner
	paperboatdAccountOf    = hostruntime.AccountOf
	// paperboatdOwnerRetry is the first wait between pairing-statement fetches (doubling, ownerFetchAttempts in all).
	paperboatdOwnerRetry = 2 * time.Second
)

const ownerFetchAttempts = 5

// BindOwner is OpBindOwner (the recorded login user's own process: pb login on Windows): paperboatd asks its own
// server which account the session's token is and pins it only when that is the id and email sent. A sign-in to
// another server is refused before the token goes anywhere. Another account of the same login user re-pins (its old
// CAs go first); another OS user or administrator never gets here (adminapi refusal).
func (d *paperboatd) BindOwner(ctx context.Context, args adminapi.BindOwnerArgs) error {
	if err := args.Validate(); err != nil {
		return paperboatdRefusal(err.Error())
	}
	if _, ok := d.platform.(supervisor.SSHKeys); !ok {
		return errNoSSHKeys
	}
	control := d.current().ControlURL
	own, err := config.NormalizeServerURL(control)
	if err != nil {
		return fmt.Errorf("read this computer's Paperboat server: %w", err)
	}
	if issuer, err := config.NormalizeServerURL(args.Issuer); err != nil || issuer != own {
		return paperboatdRefusal(fmt.Sprintf("signed in to another server; managed SSH on this computer follows %s", own))
	}
	me, err := paperboatdAccountOf(ctx, control, args.AccessToken)
	if err != nil {
		return fmt.Errorf("ask the Paperboat server which account signed in: %w", err)
	}
	if me.ID != args.AccountID || me.Email != args.Email || me.Status != "active" {
		// Account ids only: the service log keeps no email.
		line := fmt.Sprintf("the sign-in is account %q (%q), not account %q as pb login sent, or its email differs; nothing was trusted",
			me.ID, me.Status, args.AccountID)
		d.sshKeys.mu.Lock() // logRefusal's state is acceptCASet's too
		d.logRefusal("refused bind-owner: " + line)
		d.sshKeys.mu.Unlock()
		return paperboatdRefusal(line)
	}
	return d.pinOwner(ctx, me.ID)
}

// pinOwner names the account that owns this computer's machine, learnt from the server by paperboatd itself
// (BindOwner, a pairing's enrollment, recipe-bind), so PaperboatSshd trusts only that account's signed CA sets. The
// floors stay when the account does; the issue-time floor stays in any case.
func (d *paperboatd) pinOwner(ctx context.Context, accountID string) error {
	writer, ok := d.platform.(supervisor.SSHKeys)
	if !ok {
		return errNoSSHKeys
	}
	d.sshKeys.mu.Lock()
	defer d.sshKeys.mu.Unlock()
	pin, err := readCASetPin()
	if err != nil {
		// A damaged pin is replaced: the owner is being named now.
		pin = auth.CASetRecord{}
	}
	next := auth.CASetRecord{OwnerAccountID: accountID, IssuedAt: pin.IssuedAt}
	if pin.OwnerAccountID == accountID {
		next = pin
	} else if _, err := writer.ReconcileSSHAuthorizedKeys(ctx, nil, "", nil); err != nil {
		// Another account: the previous one's CAs go before the new pin, so none outlives a crash between them.
		return fmt.Errorf("remove the previous account's managed SSH CAs: %w", err)
	}
	if err := writeCASetPin(next); err != nil {
		return err
	}
	fmt.Fprintf(d.stderr, "paperboatd: managed SSH now trusts account %q on this computer\n", accountID)
	return nil
}

// recipeOwner is recipe-bind's owner step: the recipe session paperboatd itself started names the account. Where sshd
// reads the login user's own files (Unix) there is nothing to pin.
func (d *paperboatd) recipeOwner(ctx context.Context, accountID string) error {
	if _, ok := d.platform.(supervisor.SSHKeys); !ok {
		return nil
	}
	if !wire.ValidAccountID(accountID) {
		return errors.New("the recipe session named no valid account")
	}
	return d.pinOwner(ctx, accountID)
}

// pairingEnrollment is a pairing's root\enrollment.json (hostinstall): the host child's enrollment and the account
// (id and email) the administrator confirmed in the elevated pb pair.
type pairingEnrollment struct {
	HostEnrollment
	OwnerAccountID string `json:"owner_account_id"`
	OwnerEmail     string `json:"owner_email"`
}

// acceptEnrollment runs before the first host child starts. Where SYSTEM trusts managed-SSH CAs (Windows), a pairing's
// token reaches the host child only after the server's signed statement about it, fetched and verified here, names
// the account the administrator confirmed; that account becomes the owner. Otherwise the enrollment is dropped and
// the machine is not enrolled. Unix deployments hand theirs on unchanged. An accepted pairing ends the owner's
// `pb service stop` (as `pb login` does on Unix, restartEnrolledHost): the host child must start to enroll.
func (d *paperboatd) acceptEnrollment(ctx context.Context) {
	if _, ok := d.platform.(supervisor.SSHKeys); !ok {
		return
	}
	d.mu.Lock()
	offered := d.enrollment
	d.mu.Unlock()
	if offered == nil {
		return
	}
	handed, err := d.checkedEnrollment(ctx, offered)
	if err != nil {
		fmt.Fprintln(d.stderr, "paperboatd: the pairing was not used:", err)
	} else if err := d.SetOnline(ctx, true); err != nil {
		fmt.Fprintln(d.stderr, "paperboatd: going online for the new pairing failed; run `pb service start`:", err)
	}
	d.mu.Lock()
	d.enrollment = handed
	d.mu.Unlock()
}

func (d *paperboatd) checkedEnrollment(ctx context.Context, offered []byte) ([]byte, error) {
	var pairing pairingEnrollment
	if err := json.Unmarshal(offered, &pairing); err != nil {
		return nil, fmt.Errorf("read the enrollment: %w", err)
	}
	var claims wire.PairingOwnerClaims
	var err error
	wait := paperboatdOwnerRetry
	for attempt := 1; ; attempt++ {
		claims, err = paperboatdPairingOwner(ctx, d.current().ControlURL, pairing.Credential)
		var refusal *clientapi.APIError
		if err == nil || attempt == ownerFetchAttempts || errors.As(err, &refusal) && refusal.Status < 500 {
			break // a refusal (used, expired, invalid token) is final
		}
		select {
		case <-ctx.Done():
			return nil, ctx.Err()
		case <-time.After(wait):
		}
		wait *= 2
	}
	if err != nil {
		return nil, fmt.Errorf("ask the Paperboat server which account the pairing token enrols into: %w", err)
	}
	if claims.AccountID != pairing.OwnerAccountID || claims.Email != pairing.OwnerEmail {
		// Logged by acceptEnrollment: account ids only, no email.
		return nil, fmt.Errorf("the pairing token enrols into account %q, not account %q as the administrator confirmed, or its email differs",
			claims.AccountID, pairing.OwnerAccountID)
	}
	if err := d.pinOwner(ctx, claims.AccountID); err != nil {
		return nil, err
	}
	return json.Marshal(pairing.HostEnrollment)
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
		return auth.CASetRecord{}, fmt.Errorf("%w: run `pb login` as this computer's Paperboat user", err)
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

// forgetOwner removes the trusted account (set-user, uninstall: administrators' ops): its CAs leave PaperboatSshd's
// files first, then the pin, under the lock a concurrent OpSSHAuthorizedKeys takes, so no set can re-write the old
// account's CAs in between. Sets are refused until the (new) login user signs in with pb login; pb reset (the login
// user's op) never comes here.
func (d *paperboatd) forgetOwner(ctx context.Context) error {
	d.sshKeys.mu.Lock()
	defer d.sshKeys.mu.Unlock()
	if writer, ok := d.platform.(supervisor.SSHKeys); ok {
		if _, err := writer.ReconcileSSHAuthorizedKeys(ctx, nil, "", nil); err != nil {
			return fmt.Errorf("remove the managed SSH CAs: %w", err)
		}
	}
	if err := os.Remove(caSetAppliedFile()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("clear the managed SSH trusted account: %w", err)
	}
	return nil
}
