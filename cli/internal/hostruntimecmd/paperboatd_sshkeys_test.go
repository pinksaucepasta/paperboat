package hostruntimecmd

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

	clientapi "github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/auth/authtest"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"
)

func testSSHCA(t *testing.T) string {
	t.Helper()
	public, _, _ := ed25519.GenerateKey(nil)
	key, err := ssh.NewPublicKey(public)
	if err != nil {
		t.Fatal(err)
	}
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(key)))
}

func sshKeysTestPaperboatd(t *testing.T) (*paperboatd, *sshPlatform) {
	t.Helper()
	platform := &sshPlatform{fakePlatform: &fakePlatform{root: true}}
	d := testPaperboatd(t, platform.fakePlatform)
	d.stderr = &bytes.Buffer{}
	trustedRootForTest(t)
	d.platform = platform
	d.sshKeys.keys = authtest.NewKeys()
	d.record.ControlURL = testControlURL
	return d, platform
}

// testControlURL is the test service's own server, the one pb login must have signed in to.
const testControlURL = "https://control.example.test"

func caSetPin(t *testing.T) auth.CASetRecord {
	t.Helper()
	data, err := statedir.ReadRootFile(caSetAppliedFile(), 4<<10)
	pin, parseErr := auth.ParseCASetRecord(data)
	if err != nil || parseErr != nil {
		t.Fatalf("pin: %v %v", err, parseErr)
	}
	return pin
}

// serverSaysAccount makes paperboatd's own GET /v1/me answer account (id, id@example.test, active) for any token.
func serverSaysAccount(t *testing.T, account string) *[]string {
	t.Helper()
	asked := &[]string{}
	previous := paperboatdAccountOf
	t.Cleanup(func() { paperboatdAccountOf = previous })
	paperboatdAccountOf = func(_ context.Context, controlURL, token string) (clientapi.Me, error) {
		*asked = append(*asked, controlURL+" "+token)
		return clientapi.Me{ID: account, Email: account + "@example.test", Status: "active"}, nil
	}
	return asked
}

func bindTestOwner(t *testing.T, d *paperboatd, account string) {
	t.Helper()
	serverSaysAccount(t, account)
	if err := d.BindOwner(t.Context(), adminapi.BindOwnerArgs{AccountID: account, Email: account + "@example.test", AccessToken: "at_" + account, Issuer: testControlURL}); err != nil {
		t.Fatalf("bind %s: %v", account, err)
	}
}

// ownedSet signs a set for machine of account owner.
func ownedSet(owner, machine string, generation, version uint64, keys, revoked []string) adminapi.SSHAuthorizedKeysArgs {
	claims := authtest.CASet(machine, generation, version, keys, revoked)
	claims.OwnerAccountID = owner
	return adminapi.SSHAuthorizedKeysArgs{Signed: authtest.SignCASet(claims)}
}

// SYSTEM writes PaperboatSshd's files (Windows) only from sets the server signed for the account pinned by the login
// user's pb login (bind-owner), never older than the last one applied. The login user sends the sets and controls the host child,
// so nothing it says changes whose CAs are trusted: not a machine of its own account (exploit A: its CA with
// principals=pb:B), and not a detour through another machine to bring back an older set (exploit B).
func TestPaperboatdWritesOnlyVerifiedCASets(t *testing.T) {
	ca, attackerCA := testSSHCA(t), testSSHCA(t)
	revoked := []string{"paperboat:user_a:session_a:m1"}
	_, attacker, _ := ed25519.GenerateKey(nil)
	good := authtest.CASet("m1", 2, 6, []string{ca}, revoked)
	good.OwnerAccountID = "owner"
	parts := strings.Split(authtest.SignCASet(good), ".")
	stripped := good
	stripped.RevokedKeyIDs = nil
	strippedPayload, _ := json.Marshal(stripped)
	expired := good
	expired.Version, expired.IssuedAt, expired.ExpiresAt = 7, time.Now().Add(-3*time.Hour).Unix(), time.Now().Add(-2*time.Hour).Unix()
	older := good
	older.Version, older.RevokedKeyIDs, older.IssuedAt = 5, nil, good.IssuedAt-60
	forged := good
	forged.Keys = []string{attackerCA}

	d, platform := sshKeysTestPaperboatd(t)
	if err := d.SSHAuthorizedKeys(t.Context(), adminapi.SSHAuthorizedKeysArgs{Signed: authtest.SignCASet(good)}); !errors.Is(err, adminapi.ErrOwnerUntrusted) || platform.writes != 0 {
		t.Fatalf("a set before the login user signed in: %v writes %d", err, platform.writes)
	}
	bindTestOwner(t, d, "owner")
	steps := []struct {
		name   string
		args   adminapi.SSHAuthorizedKeysArgs
		writes bool
	}{
		{"the owner's set", adminapi.SSHAuthorizedKeysArgs{Signed: authtest.SignCASet(good)}, true},
		{"a CA signed by another key", adminapi.SSHAuthorizedKeysArgs{Signed: authtest.Sign(attacker, authtest.KeyID, wire.CASetType, forged)}, false},
		{"the revocation list stripped", adminapi.SSHAuthorizedKeysArgs{Signed: parts[0] + "." + base64.RawURLEncoding.EncodeToString(strippedPayload) + "." + parts[2]}, false},
		{"a replayed older version", adminapi.SSHAuthorizedKeysArgs{Signed: authtest.SignCASet(older)}, false},
		{"an expired set", adminapi.SSHAuthorizedKeysArgs{Signed: authtest.SignCASet(expired)}, false},
		{"exploit A: a machine of another account", ownedSet("attacker", "m2", 1, 1, []string{attackerCA}, nil), false},
		{"an older installation's set", ownedSet("owner", "m1", 1, 7, []string{ca}, nil), false},
		{"unsigned JSON", adminapi.SSHAuthorizedKeysArgs{Signed: `{"keys":["` + attackerCA + `"],"principal":"pb:m2"}`}, false},
		{"the same set again", adminapi.SSHAuthorizedKeysArgs{Signed: authtest.SignCASet(good)}, true},
	}
	for _, step := range steps {
		writes := platform.writes
		err := d.SSHAuthorizedKeys(t.Context(), step.args)
		if wrote := platform.writes > writes; wrote != step.writes || (err == nil) != step.writes {
			t.Fatalf("%s: wrote=%t err=%v", step.name, wrote, err)
		}
		if step.writes && (len(platform.keys) != 1 || platform.keys[0] != ca || len(platform.revoked) != 1) {
			t.Fatalf("%s: wrote keys %v revoked %v", step.name, platform.keys, platform.revoked)
		}
	}
	pin := caSetPin(t)
	if pin.OwnerAccountID != "owner" || pin.MachineID != "m1" || pin.Generation != 2 || pin.Version != 6 || pin.IssuedAt != good.IssuedAt {
		t.Fatalf("pin %+v", pin)
	}
	if log := d.stderr.(*bytes.Buffer).String(); !strings.Contains(log, `refused a managed SSH CA set (trusted account "owner", last machine "m1" generation 2 version 6)`) {
		t.Fatalf("refusals not logged: %q", log)
	}
	// Exploit B: the owner's newer set for another machine (this computer paired again) is accepted; the first
	// machine's older set, missing a revocation, is not brought back by the detour.
	repaired := authtest.CASet("m2", 1, 1, []string{ca}, []string{"paperboat:user_a:session_a:m2"})
	repaired.OwnerAccountID, repaired.IssuedAt = "owner", good.IssuedAt+1
	if err := d.SSHAuthorizedKeys(t.Context(), adminapi.SSHAuthorizedKeysArgs{Signed: authtest.SignCASet(repaired)}); err != nil {
		t.Fatalf("the owner's re-paired machine: %v", err)
	}
	if err := d.SSHAuthorizedKeys(t.Context(), adminapi.SSHAuthorizedKeysArgs{Signed: authtest.SignCASet(good)}); !errors.Is(err, auth.ErrCASetStale) {
		t.Fatalf("exploit B: the first machine's set issued before the detour: %v", err)
	}
	if err := d.SSHAuthorizedKeys(t.Context(), adminapi.SSHAuthorizedKeysArgs{Signed: authtest.SignCASet(older)}); !errors.Is(err, auth.ErrCASetStale) {
		t.Fatalf("exploit B: the first machine's older set after the detour: %v", err)
	}
	// pb reset is the login user's op: the trusted account stays, and another account's set is still refused, as "run
	// pb login" (the login user signed in as another account and its re-pin failed).
	if err := d.Reset(t.Context()); err != nil {
		t.Fatal(err)
	}
	if after := caSetPin(t); after.OwnerAccountID != "owner" {
		t.Fatalf("pin after reset %+v", after)
	}
	if err := d.SSHAuthorizedKeys(t.Context(), ownedSet("attacker", "m2", 1, 2, []string{attackerCA}, nil)); !errors.Is(err, adminapi.ErrOwnerUntrusted) {
		t.Fatalf("another account's set after reset: %v", err)
	}
	// Binding the same account again keeps its floors; binding another account removes the previous one's CAs first.
	before := caSetPin(t)
	bindTestOwner(t, d, "owner")
	if after := caSetPin(t); after != before {
		t.Fatalf("re-binding the same account moved the floors: %+v -> %+v", before, after)
	}
	writes := platform.writes
	bindTestOwner(t, d, "other")
	if platform.writes != writes+1 || platform.keys != nil {
		t.Fatalf("binding another account kept the previous CAs: %d writes keys %v", platform.writes-writes, platform.keys)
	}
	if err := d.SSHAuthorizedKeys(t.Context(), ownedSet("owner", "m2", 1, 2, []string{ca}, nil)); !errors.Is(err, adminapi.ErrOwnerUntrusted) {
		t.Fatalf("the previous account's set: %v", err)
	}
}

// set-user and uninstall (administrators' ops) remove the trusted account and its CAs, files first; sets then wait
// for the login user's pb login again.
func TestPaperboatdSetUserAndUninstallForgetTheOwner(t *testing.T) {
	ca := testSSHCA(t)
	for _, op := range []string{"set-user", "set-user whose record write fails", "uninstall"} {
		t.Run(op, func(t *testing.T) {
			d, platform := sshKeysTestPaperboatd(t)
			bindTestOwner(t, d, "owner")
			if err := d.SSHAuthorizedKeys(t.Context(), ownedSet("owner", "m1", 1, 1, []string{ca}, nil)); err != nil {
				t.Fatal(err)
			}
			if op == "uninstall" {
				if err := d.Uninstall(t.Context()); err != nil {
					t.Fatal(err)
				}
			} else {
				// The record write is the test's (root or not, it runs the same): when it happens the old owner's CAs
				// and pin are already gone; when it fails they stay gone (fail closed: nobody is trusted).
				var writes []string
				d.writeInstall = func(next statedir.Install) error {
					_, pinErr := statedir.ReadRootFile(caSetAppliedFile(), 4<<10)
					writes = append(writes, fmt.Sprintf("%s keys=%v pin=%v", next.LoginUser, platform.keys != nil, !errors.Is(pinErr, os.ErrNotExist)))
					if op == "set-user whose record write fails" {
						return errors.New("no space left on device")
					}
					return nil
				}
				name := otherLoginUserForTest(t)
				err := d.SetUser(t.Context(), adminapi.SetUserArgs{User: name})
				if (err != nil) != (op == "set-user whose record write fails") {
					t.Fatalf("%s: %v", op, err)
				}
				if len(writes) != 1 || !strings.HasSuffix(writes[0], " keys=false pin=false") {
					t.Fatalf("%s: the record was written with %q", op, writes)
				}
			}
			if platform.keys != nil {
				t.Fatalf("%s kept the CAs %v", op, platform.keys)
			}
			if _, err := statedir.ReadRootFile(caSetAppliedFile(), 4<<10); !errors.Is(err, os.ErrNotExist) {
				t.Fatalf("%s kept the trusted account: %v", op, err)
			}
			if err := d.SSHAuthorizedKeys(t.Context(), ownedSet("owner", "m1", 1, 2, []string{ca}, nil)); !errors.Is(err, adminapi.ErrOwnerUntrusted) {
				t.Fatalf("a set after %s: %v", op, err)
			}
		})
	}
}

func TestPaperboatdBindOwnerChecksItsArguments(t *testing.T) {
	d, _ := sshKeysTestPaperboatd(t)
	asked := serverSaysAccount(t, "owner")
	for _, args := range []adminapi.BindOwnerArgs{
		{AccountID: "", Email: "a@example.test", AccessToken: "at", Issuer: testControlURL},
		{AccountID: "user 1", Email: "a@example.test", AccessToken: "at", Issuer: testControlURL},
		{AccountID: strings.Repeat("a", 129), Email: "a@example.test", AccessToken: "at", Issuer: testControlURL},
		{AccountID: `a"b`, Email: "a@example.test", AccessToken: "at", Issuer: testControlURL},
		{AccountID: "a\nb", Email: "a@example.test", AccessToken: "at", Issuer: testControlURL},
		{AccountID: "owner", Email: "", AccessToken: "at", Issuer: testControlURL},
		{AccountID: "owner", Email: "owner@example.test", AccessToken: "", Issuer: testControlURL},
		{AccountID: "owner", Email: "owner@example.test", AccessToken: strings.Repeat("a", 4<<10+1), Issuer: testControlURL},
		{AccountID: "owner", Email: "owner@example.test", AccessToken: "at"},
	} {
		if err := d.BindOwner(t.Context(), args); err == nil {
			t.Errorf("bound %+v", args)
		}
	}
	if len(*asked) != 0 {
		t.Fatalf("refused arguments still reached the server: %q", *asked)
	}
	if _, err := statedir.ReadRootFile(caSetAppliedFile(), 4<<10); err == nil {
		t.Fatal("a refused bind wrote the pin")
	}
}

// The pin moves before the files are written: a failed write leaves the floor at the new set, so the set it replaced
// cannot be replayed, and the same set passes when the write is retried.
func TestPaperboatdPinsTheSetBeforeWritingIt(t *testing.T) {
	ca := testSSHCA(t)
	d, platform := sshKeysTestPaperboatd(t)
	bindTestOwner(t, d, "owner")
	if err := d.SSHAuthorizedKeys(t.Context(), ownedSet("owner", "m1", 2, 6, []string{ca}, nil)); err != nil {
		t.Fatal(err)
	}
	platform.fail = errors.New("disk full")
	newer := ownedSet("owner", "m1", 2, 7, []string{ca}, []string{"paperboat:user_a:session_a:m1"})
	if err := d.SSHAuthorizedKeys(t.Context(), newer); !errors.Is(err, platform.fail) {
		t.Fatalf("failed write: %v", err)
	}
	platform.fail = nil
	if err := d.SSHAuthorizedKeys(t.Context(), ownedSet("owner", "m1", 2, 6, []string{ca}, nil)); !errors.Is(err, auth.ErrCASetStale) {
		t.Fatalf("the replaced set after a failed write: %v", err)
	}
	if err := d.SSHAuthorizedKeys(t.Context(), newer); err != nil || len(platform.revoked) != 1 {
		t.Fatalf("retried write: %v revoked %v", err, platform.revoked)
	}
}

// The login user writes its own runtime identity and registration; nothing it writes there changes what SYSTEM
// trusts: a forged identity for machine m2 neither trusts an account nor moves the pin.
func TestPaperboatdIgnoresTheLoginUsersIdentityFiles(t *testing.T) {
	ca := testSSHCA(t)
	d, platform := sshKeysTestPaperboatd(t)
	forged := []byte(`{"version":1,"machine_id":"m2","installation_generation":9,"account_id":"attacker"}`)
	for _, dir := range []string{statedir.UserDir(), statedir.RuntimeDir()} {
		if err := os.MkdirAll(dir, 0o700); err != nil {
			t.Fatal(err)
		}
		for _, name := range []string{"runtime-identity.json", "machine-registration.json"} {
			if err := os.WriteFile(filepath.Join(dir, name), forged, 0o600); err != nil {
				t.Fatal(err)
			}
		}
	}
	m2 := ownedSet("attacker", "m2", 9, 1, []string{ca}, nil)
	if err := d.SSHAuthorizedKeys(t.Context(), m2); !errors.Is(err, adminapi.ErrOwnerUntrusted) {
		t.Fatalf("the forged machine's set before any bind: %v", err)
	}
	bindTestOwner(t, d, "owner")
	writes := platform.writes
	if err := d.SSHAuthorizedKeys(t.Context(), m2); !errors.Is(err, adminapi.ErrOwnerUntrusted) || platform.writes != writes {
		t.Fatalf("the forged machine's set after the bind: %v writes %d", err, platform.writes-writes)
	}
	if err := d.SSHAuthorizedKeys(t.Context(), ownedSet("owner", "m1", 2, 1, []string{ca}, nil)); err != nil {
		t.Fatalf("the owner's set: %v", err)
	}
	if pin := caSetPin(t); pin.OwnerAccountID != "owner" || pin.MachineID != "m1" {
		t.Fatalf("pin %+v", pin)
	}
}

// pb login's bind-owner carries the login user's session token; paperboatd asks the server itself which account that
// is (GET /v1/me with the token, over its own transport) and pins only the id and email sent. A token of another
// account, or another email beside it, pins nothing.
func TestPaperboatdBindOwnerTrustsOnlyTheAccountTheServerNamesForTheSignIn(t *testing.T) {
	d, _ := sshKeysTestPaperboatd(t)
	asked := serverSaysAccount(t, "attacker")
	for name, args := range map[string]adminapi.BindOwnerArgs{
		"token of another account": {AccountID: "owner", Email: "owner@example.test", AccessToken: "at_attacker", Issuer: testControlURL},
		"another email was shown":  {AccountID: "attacker", Email: "owner@example.test", AccessToken: "at_attacker", Issuer: testControlURL},
	} {
		if err := d.BindOwner(t.Context(), args); err == nil || !strings.Contains(err.Error(), "nothing was trusted") {
			t.Fatalf("%s: %v", name, err)
		}
	}
	if _, err := statedir.ReadRootFile(caSetAppliedFile(), 4<<10); err == nil {
		t.Fatal("a refused bind wrote the pin")
	}
	if (*asked)[0] != "https://control.example.test at_attacker" {
		t.Fatalf("paperboatd asked %q", *asked)
	}
	if err := d.BindOwner(t.Context(), adminapi.BindOwnerArgs{AccountID: "attacker", Email: "attacker@example.test", AccessToken: "at_attacker", Issuer: testControlURL}); err != nil {
		t.Fatal(err)
	}
	if pin := caSetPin(t); pin.OwnerAccountID != "attacker" {
		t.Fatalf("pin = %+v", pin)
	}
}

// A sign-in to another server never sends its token to this computer's server, and an account the server does not
// call active pins nothing.
func TestPaperboatdBindOwnerRefusesAnotherServerAndAnInactiveAccount(t *testing.T) {
	d, _ := sshKeysTestPaperboatd(t)
	asked := serverSaysAccount(t, "owner")
	args := adminapi.BindOwnerArgs{AccountID: "owner", Email: "owner@example.test", AccessToken: "at_owner", Issuer: "https://other.example.test"}
	if err := d.BindOwner(t.Context(), args); err == nil || !strings.Contains(err.Error(), "follows "+testControlURL) || len(*asked) != 0 {
		t.Fatalf("another server: %v, asked %q", err, *asked)
	}
	previous := paperboatdAccountOf
	paperboatdAccountOf = func(context.Context, string, string) (clientapi.Me, error) {
		return clientapi.Me{ID: "owner", Email: "owner@example.test", Status: "suspended"}, nil
	}
	defer func() { paperboatdAccountOf = previous }()
	args.Issuer = testControlURL + "/"
	if err := d.BindOwner(t.Context(), args); err == nil || !strings.Contains(err.Error(), "nothing was trusted") {
		t.Fatalf("a suspended account: %v", err)
	}
	if _, err := statedir.ReadRootFile(caSetAppliedFile(), 4<<10); err == nil {
		t.Fatal("a refused bind wrote the pin")
	}
}

// M2/M3: a pairing's token reaches the host child only after paperboatd fetched the server's signed statement about it
// and that names the account (id and email) the administrator confirmed in the elevated pb pair; the owner is pinned
// first. A swapped token, a forged confirmation or an unreachable server enrols nothing and pins nothing.
func TestPaperboatdChecksThePairingOwnerBeforeTheHostChildGetsTheToken(t *testing.T) {
	previous, paired, retry := paperboatdPairingOwner, paperboatdPairedMachine, paperboatdOwnerRetry
	t.Cleanup(func() {
		paperboatdPairingOwner, paperboatdPairedMachine, paperboatdOwnerRetry = previous, paired, retry
	})
	paperboatdPairedMachine = func(context.Context, string, string) (wire.PairingOwnerClaims, error) {
		return wire.PairingOwnerClaims{}, &clientapi.APIError{Status: 400, Code: "enrollment_token_invalid"}
	}
	paperboatdOwnerRetry = time.Millisecond
	pairing := []byte(`{"enrollment_credential":"pbe_token","machine_id":"m1","name":"build-box","owner_account_id":"owner","owner_email":"owner@example.test"}`)
	statement := func(account, email string, err error) *int {
		calls := new(int)
		paperboatdPairingOwner = func(_ context.Context, controlURL, token string) (wire.PairingOwnerClaims, error) {
			*calls++
			if controlURL != "https://control.example.test" || token != "pbe_token" {
				t.Errorf("asked %s about %q", controlURL, token)
			}
			return wire.PairingOwnerClaims{AccountID: account, Email: email}, err
		}
		return calls
	}
	start := func(t *testing.T) *paperboatd {
		d, _ := sshKeysTestPaperboatd(t)
		d.enrollment = pairing
		// The owner stopped this machine (pb daemon stop) before it was revoked and paired again (S5).
		if err := os.WriteFile(statedir.OfflineFile(), nil, 0o600); err != nil {
			t.Fatal(err)
		}
		return d
	}
	for name, test := range map[string]struct {
		account, email string
		err            error
		calls          int
	}{
		"token of another account": {account: "attacker", email: "attacker@example.test", calls: 1},
		"confirmation forged":      {account: "attacker", email: "owner@example.test", calls: 1},
		"server unreachable":       {err: errors.New("dial tcp: no route"), calls: ownerFetchAttempts},
		"token already used":       {err: &clientapi.APIError{Status: 409, Code: "enrollment_token_used"}, calls: 1},
	} {
		t.Run(name, func(t *testing.T) {
			d := start(t)
			calls := statement(test.account, test.email, test.err)
			d.acceptEnrollment(t.Context())
			if d.enrollment != nil || *calls != test.calls {
				t.Fatalf("enrollment %q after %d fetches", d.enrollment, *calls)
			}
			if _, err := statedir.ReadRootFile(caSetAppliedFile(), 4<<10); err == nil {
				t.Fatal("a refused pairing wrote the pin")
			}
			if !offline() {
				t.Fatal("a refused pairing undid the owner's stop")
			}
		})
	}
	d := start(t)
	statement("owner", "owner@example.test", nil)
	d.acceptEnrollment(t.Context())
	if string(d.enrollment) != `{"enrollment_credential":"pbe_token","machine_id":"m1","name":"build-box"}` { // pb pair --name too
		t.Fatalf("the host child gets %s", d.enrollment)
	}
	if pin := caSetPin(t); pin.OwnerAccountID != "owner" {
		t.Fatalf("pin = %+v", pin)
	}
	if offline() {
		t.Fatal("an accepted pairing left the machine stopped: its host child never starts to enroll")
	}
	// Where the system's sshd reads the login user's own files (Unix) a deployment's enrollment passes unchanged.
	unix := testPaperboatd(t, &fakePlatform{root: true})
	unix.enrollment = []byte(`{"enrollment_credential":"pbe_token"}`)
	unix.acceptEnrollment(t.Context())
	if string(unix.enrollment) != `{"enrollment_credential":"pbe_token"}` {
		t.Fatalf("unix enrollment = %s", unix.enrollment)
	}
}

// bind-owner's refusal and a CA set's refusal both log through sshKeysState; run under -race, they take one lock.
func TestRefusalLogsShareTheSSHKeysLock(t *testing.T) {
	d, _ := sshKeysTestPaperboatd(t)
	previous := paperboatdAccountOf
	t.Cleanup(func() { paperboatdAccountOf = previous })
	paperboatdAccountOf = func(context.Context, string, string) (clientapi.Me, error) {
		return clientapi.Me{ID: "attacker", Email: "attacker@example.test", Status: "active"}, nil
	}
	set := ownedSet("owner", "m1", 1, 1, []string{testSSHCA(t)}, nil)
	var wg sync.WaitGroup
	for range 20 {
		wg.Add(2)
		go func() {
			defer wg.Done()
			_ = d.BindOwner(t.Context(), adminapi.BindOwnerArgs{AccountID: "owner", Email: "owner@example.test", AccessToken: "at", Issuer: testControlURL})
		}()
		go func() {
			defer wg.Done()
			_ = d.SSHAuthorizedKeys(t.Context(), set)
		}()
	}
	wg.Wait()
	if log := d.stderr.(*bytes.Buffer).String(); strings.Contains(log, "@example.test") {
		t.Fatalf("the service log holds an email: %q", log)
	}
}

// An admin sets up a team's machine again that somebody else had added: the server keeps it under that person's account,
// and signs so for the pairing's own token. That account is trusted for this one machine, whoever signs in there later.
func TestPaperboatdTrustsTheAccountTheServerKeepsAPairedMachineUnder(t *testing.T) {
	previousOwner, previousPaired, previousMachine := paperboatdPairingOwner, paperboatdPairedMachine, paperboatdMachineOf
	t.Cleanup(func() {
		paperboatdPairingOwner, paperboatdPairedMachine, paperboatdMachineOf = previousOwner, previousPaired, previousMachine
	})
	used := false
	paperboatdPairingOwner = func(context.Context, string, string) (wire.PairingOwnerClaims, error) {
		if used {
			return wire.PairingOwnerClaims{}, &clientapi.APIError{Status: 409, Code: "enrollment_token_used"}
		}
		return wire.PairingOwnerClaims{AccountID: "admin", Email: "admin@example.test"}, nil
	}
	paperboatdPairedMachine = func(_ context.Context, controlURL, token string) (wire.PairingOwnerClaims, error) {
		if controlURL != testControlURL || token != "pbe_token" {
			t.Errorf("asked %s about %q", controlURL, token)
		}
		return wire.PairingOwnerClaims{AccountID: "admin", Email: "admin@example.test", MachineID: "m1", MachineAccountID: "enroller"}, nil
	}
	team := "team-1"
	paperboatdMachineOf = func(_ context.Context, _, _, machine string) (clientapi.UserMachine, error) {
		return clientapi.UserMachine{ID: machine, OwnerTeamID: team}, nil
	}
	pairing := []byte(`{"enrollment_credential":"pbe_token","owner_account_id":"admin","owner_email":"admin@example.test"}`)
	ca := testSSHCA(t)
	start := func(t *testing.T) (*paperboatd, *int) {
		d, _ := sshKeysTestPaperboatd(t)
		confirmed := new(int)
		d.enrollmentConfirmed = func() { *confirmed++ }
		d.enrollment = pairing
		d.acceptEnrollment(t.Context())
		return d, confirmed
	}
	trustsOnlyThatMachine := func(t *testing.T, d *paperboatd) {
		t.Helper()
		if pin := caSetPin(t); pin.OwnerAccountID != "enroller" || pin.MachineID != "m1" || !pin.OneMachine {
			t.Fatalf("pin = %+v", pin)
		}
		if err := d.SSHAuthorizedKeys(t.Context(), ownedSet("enroller", "m1", 2, 6, []string{ca}, nil)); err != nil {
			t.Fatalf("the team's machine: %v", err)
		}
		for what, set := range map[string]adminapi.SSHAuthorizedKeysArgs{
			"the admin's own machine":     ownedSet("admin", "m9", 1, 1, []string{ca}, nil),
			"the machine under the admin": ownedSet("admin", "m1", 2, 7, []string{ca}, nil),
			"another machine of who left": ownedSet("enroller", "m2", 1, 1, []string{ca}, nil),
			"an older set of the machine": ownedSet("enroller", "m1", 2, 5, []string{ca}, nil),
			"an older installation's set": ownedSet("enroller", "m1", 1, 7, []string{ca}, nil),
		} {
			if err := d.SSHAuthorizedKeys(t.Context(), set); err == nil {
				t.Errorf("%s was trusted", what)
			}
		}
	}
	signIn := func(t *testing.T, d *paperboatd, account string) {
		t.Helper()
		serverSaysAccount(t, account)
		if err := d.BindOwner(t.Context(), adminapi.BindOwnerArgs{AccountID: account, Email: account + "@example.test", AccessToken: "at", Issuer: testControlURL, MachineID: "m1"}); err != nil {
			t.Fatal(err)
		}
	}

	d, confirmed := start(t)
	handed := d.enrollment
	if pin := caSetPin(t); pin.OwnerAccountID != "admin" || handed == nil {
		t.Fatalf("before the machine enrolled: pin %+v, handed %q", pin, handed)
	}
	d.enrolled(t.Context(), handed)
	if *confirmed != 1 {
		t.Fatal("the used enrollment stays on disk")
	}
	trustsOnlyThatMachine(t, d)
	signIn(t, d, "admin")
	signIn(t, d, "member")
	trustsOnlyThatMachine(t, d)
	// Who may not see the machine changes nothing and is told; nor does a server that cannot say.
	answer := paperboatdMachineOf
	for _, status := range []int{401, 403, 404, 429, 503} {
		paperboatdMachineOf = func(context.Context, string, string, string) (clientapi.UserMachine, error) {
			return clientapi.UserMachine{}, &clientapi.APIError{Status: status}
		}
		serverSaysAccount(t, "member")
		if err := d.BindOwner(t.Context(), adminapi.BindOwnerArgs{AccountID: "member", Email: "member@example.test", AccessToken: "at", Issuer: testControlURL, MachineID: "m1"}); err == nil || !strings.Contains(err.Error(), "keeps the account it trusts") {
			t.Errorf("the server answers %d: %v", status, err)
		}
	}
	paperboatdMachineOf = answer
	trustsOnlyThatMachine(t, d)
	// Taken out of the team, the computer follows its next sign-in as any other.
	team = ""
	signIn(t, d, "member")
	if pin := caSetPin(t); pin.OwnerAccountID != "member" || pin.OneMachine {
		t.Fatalf("pin after a personal sign-in = %+v", pin)
	}

	// The service restarted between the enrollment and the server's answer: it asks again and offers the token to nobody.
	used, team = true, "team-1"
	d, confirmed = start(t)
	if d.enrollment != nil || *confirmed != 1 {
		t.Fatalf("a used token was offered again (%q) or stays on disk", d.enrollment)
	}
	trustsOnlyThatMachine(t, d)

	// Who added the team's machine paired it, and managed SSH has sent nothing yet: a member's sign-in moves no trust.
	d, _ = sshKeysTestPaperboatd(t)
	bindTestOwner(t, d, "enroller")
	signIn(t, d, "member")
	if err := d.SSHAuthorizedKeys(t.Context(), ownedSet("enroller", "m1", 1, 1, []string{ca}, nil)); err != nil {
		t.Errorf("the first set after a member signed in: %v", err)
	}

	// The server is away for longer than any fixed number of tries; the service goes on asking.
	retry := paperboatdOwnerRetry
	t.Cleanup(func() { paperboatdOwnerRetry = retry })
	paperboatdOwnerRetry = time.Microsecond
	reach, tries := paperboatdPairedMachine, 0
	away := func(until int, then func()) {
		tries = 0
		paperboatdPairedMachine = func(ctx context.Context, controlURL, token string) (wire.PairingOwnerClaims, error) {
			if tries++; tries < until {
				return wire.PairingOwnerClaims{}, errors.New("dial tcp: no route")
			}
			then()
			return reach(ctx, controlURL, token)
		}
	}
	used = false
	d, confirmed = start(t)
	away(3*ownerFetchAttempts, func() {})
	d.enrolled(t.Context(), d.enrollment)
	if tries != 3*ownerFetchAttempts || *confirmed != 1 {
		t.Fatalf("%d tries, confirmed %d", tries, *confirmed)
	}
	trustsOnlyThatMachine(t, d)
	// An administrator removed the trust meanwhile: the late answer brings nobody back.
	d, _ = start(t)
	away(2, func() {
		if err := d.forgetOwner(t.Context()); err != nil {
			t.Error(err)
		}
	})
	d.enrolled(t.Context(), d.enrollment)
	if _, err := statedir.ReadRootFile(caSetAppliedFile(), 4<<10); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("a late answer trusted somebody after set-user: %v", err)
	}
}
