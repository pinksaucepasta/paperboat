package hostruntimecmd

import (
	"bytes"
	"crypto/ed25519"
	"encoding/base64"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"golang.org/x/crypto/ssh"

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
	return d, platform
}

func caSetPin(t *testing.T) auth.CASetRecord {
	t.Helper()
	data, err := statedir.ReadRootFile(caSetAppliedFile(), 4<<10)
	pin, parseErr := auth.ParseCASetRecord(data)
	if err != nil || parseErr != nil {
		t.Fatalf("pin: %v %v", err, parseErr)
	}
	return pin
}

func bindTestMachine(t *testing.T, d *paperboatd, machineID string, generation uint64) {
	t.Helper()
	if err := d.BindMachine(t.Context(), adminapi.BindMachineArgs{MachineID: machineID, Generation: generation}); err != nil {
		t.Fatalf("bind %s/%d: %v", machineID, generation, err)
	}
}

// SYSTEM writes PaperboatSshd's files (Windows) only from sets the server signed for the machine an administrator
// bound (the elevated pair's bind-machine), at no lower installation generation and no older version. The login user
// sends the sets and controls the host child, so nothing it says moves the pin: not another machine of its own
// account (exploit A: its CA with principals=pb:B), and not a detour through another machine to reset the version
// floor (exploit B).
func TestPaperboatdWritesOnlyVerifiedCASets(t *testing.T) {
	ca, attackerCA := testSSHCA(t), testSSHCA(t)
	revoked := []string{"paperboat:user_a:session_a:m1"}
	_, attacker, _ := ed25519.GenerateKey(nil)
	good := authtest.CASet("m1", 2, 6, []string{ca}, revoked)
	parts := strings.Split(authtest.SignCASet(good), ".")
	stripped := good
	stripped.RevokedKeyIDs = nil
	strippedPayload, _ := json.Marshal(stripped)
	expired := authtest.CASet("m1", 2, 7, []string{ca}, revoked)
	expired.IssuedAt, expired.ExpiresAt = time.Now().Add(-3*time.Hour).Unix(), time.Now().Add(-2*time.Hour).Unix()

	d, platform := sshKeysTestPaperboatd(t)
	if err := d.SSHAuthorizedKeys(t.Context(), adminapi.SSHAuthorizedKeysArgs{Signed: authtest.SignCASet(good)}); !errors.Is(err, errCASetUnbound) || platform.writes != 0 {
		t.Fatalf("a set before any administrator bound the machine: %v writes %d", err, platform.writes)
	}
	bindTestMachine(t, d, "m1", 2)
	steps := []struct {
		name   string
		token  string
		writes bool
	}{
		{"the bound machine's set", authtest.SignCASet(good), true},
		{"a CA signed by another key", authtest.Sign(attacker, authtest.KeyID, wire.CASetType, authtest.CASet("m1", 2, 7, []string{attackerCA}, nil)), false},
		{"the revocation list stripped", parts[0] + "." + base64.RawURLEncoding.EncodeToString(strippedPayload) + "." + parts[2], false},
		{"a replayed older version", authtest.SignCASet(authtest.CASet("m1", 2, 5, []string{ca}, nil)), false},
		{"an expired set", authtest.SignCASet(expired), false},
		{"exploit A: another machine of the account", authtest.SignCASet(authtest.CASet("m2", 1, 1, []string{attackerCA}, nil)), false},
		{"exploit B: then the pinned machine's older set", authtest.SignCASet(authtest.CASet("m1", 2, 5, []string{ca}, nil)), false},
		{"an older installation's set", authtest.SignCASet(authtest.CASet("m1", 1, 7, []string{ca}, nil)), false},
		{"unsigned JSON", `{"keys":["` + attackerCA + `"],"principal":"pb:m2"}`, false},
		{"the same set again", authtest.SignCASet(good), true},
	}
	for _, step := range steps {
		writes := platform.writes
		err := d.SSHAuthorizedKeys(t.Context(), adminapi.SSHAuthorizedKeysArgs{Signed: step.token})
		if wrote := platform.writes > writes; wrote != step.writes || (err == nil) != step.writes {
			t.Fatalf("%s: wrote=%t err=%v", step.name, wrote, err)
		}
		if step.writes && (len(platform.keys) != 1 || platform.keys[0] != ca || len(platform.revoked) != 1) {
			t.Fatalf("%s: wrote keys %v revoked %v", step.name, platform.keys, platform.revoked)
		}
	}
	if pin := caSetPin(t); pin != (auth.CASetRecord{MachineID: "m1", Generation: 2, Version: 6}) {
		t.Fatalf("pin %+v", pin)
	}
	if log := d.stderr.(*bytes.Buffer).String(); !strings.Contains(log, `refused a managed SSH CA set (bound machine "m1" generation 2 version 6)`) {
		t.Fatalf("refusals not logged: %q", log)
	}
	// A reinstall over the machine moves its generation up; the pin follows, the version floor stays.
	if err := d.SSHAuthorizedKeys(t.Context(), adminapi.SSHAuthorizedKeysArgs{Signed: authtest.SignCASet(authtest.CASet("m1", 3, 6, []string{ca}, revoked))}); err != nil {
		t.Fatalf("reinstalled machine: %v", err)
	}
	if pin := caSetPin(t); pin != (auth.CASetRecord{MachineID: "m1", Generation: 3, Version: 6}) {
		t.Fatalf("pin after reinstall %+v", pin)
	}
	// pb reset is the login user's op: the pin stays, and the other machine's set is still refused.
	if err := d.Reset(t.Context(), adminapi.ResetArgs{}); err != nil {
		t.Fatal(err)
	}
	if pin := caSetPin(t); pin != (auth.CASetRecord{MachineID: "m1", Generation: 3, Version: 6}) {
		t.Fatalf("pin after reset %+v", pin)
	}
	if err := d.SSHAuthorizedKeys(t.Context(), adminapi.SSHAuthorizedKeysArgs{Signed: authtest.SignCASet(authtest.CASet("m2", 1, 1, []string{attackerCA}, nil))}); !errors.Is(err, auth.ErrCASetWrongMachine) {
		t.Fatalf("another machine's set after reset: %v", err)
	}
	// Re-binding the same machine keeps its version floor; binding another machine starts that machine's floor.
	bindTestMachine(t, d, "m1", 3)
	bindTestMachine(t, d, "m1", 1)
	if pin := caSetPin(t); pin != (auth.CASetRecord{MachineID: "m1", Generation: 3, Version: 6}) {
		t.Fatalf("re-binding the same machine lowered its floors: %+v", pin)
	}
	bindTestMachine(t, d, "m2", 1)
	if err := d.SSHAuthorizedKeys(t.Context(), adminapi.SSHAuthorizedKeysArgs{Signed: authtest.SignCASet(authtest.CASet("m2", 1, 1, []string{ca}, nil))}); err != nil {
		t.Fatalf("the newly bound machine's set: %v", err)
	}
	// set-user and uninstall (an administrator's ops) clear the pin: sets wait for the next elevated pair.
	if err := clearCASetPin(); err != nil {
		t.Fatal(err)
	}
	if err := d.SSHAuthorizedKeys(t.Context(), adminapi.SSHAuthorizedKeysArgs{Signed: authtest.SignCASet(authtest.CASet("m2", 1, 2, []string{ca}, nil))}); !errors.Is(err, errCASetUnbound) {
		t.Fatalf("a set after set-user: %v", err)
	}
}

func TestPaperboatdBindMachineChecksItsArguments(t *testing.T) {
	d, _ := sshKeysTestPaperboatd(t)
	for name, args := range map[string]adminapi.BindMachineArgs{
		"no machine":    {Generation: 1},
		"no generation": {MachineID: "m1"},
		"bad machine":   {MachineID: "m1 m2", Generation: 1},
	} {
		if err := d.BindMachine(t.Context(), args); err == nil {
			t.Errorf("%s: bound %+v", name, args)
		}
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
	bindTestMachine(t, d, "m1", 2)
	if err := d.SSHAuthorizedKeys(t.Context(), adminapi.SSHAuthorizedKeysArgs{Signed: authtest.SignCASet(authtest.CASet("m1", 2, 6, []string{ca}, nil))}); err != nil {
		t.Fatal(err)
	}
	platform.fail = errors.New("disk full")
	newer := authtest.SignCASet(authtest.CASet("m1", 2, 7, []string{ca}, []string{"paperboat:user_a:session_a:m1"}))
	if err := d.SSHAuthorizedKeys(t.Context(), adminapi.SSHAuthorizedKeysArgs{Signed: newer}); !errors.Is(err, platform.fail) {
		t.Fatalf("failed write: %v", err)
	}
	platform.fail = nil
	if err := d.SSHAuthorizedKeys(t.Context(), adminapi.SSHAuthorizedKeysArgs{Signed: authtest.SignCASet(authtest.CASet("m1", 2, 6, []string{ca}, nil))}); !errors.Is(err, auth.ErrCASetStale) {
		t.Fatalf("the replaced set after a failed write: %v", err)
	}
	if err := d.SSHAuthorizedKeys(t.Context(), adminapi.SSHAuthorizedKeysArgs{Signed: newer}); err != nil || len(platform.revoked) != 1 {
		t.Fatalf("retried write: %v revoked %v", err, platform.revoked)
	}
}

// The login user writes its own runtime identity and registration; nothing it writes there names the machine
// SYSTEM trusts: a forged identity for machine m2 neither binds nor moves the pin.
func TestPaperboatdIgnoresTheLoginUsersIdentityFiles(t *testing.T) {
	ca := testSSHCA(t)
	d, platform := sshKeysTestPaperboatd(t)
	forged := []byte(`{"version":1,"machine_id":"m2","installation_generation":9}`)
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
	m2 := adminapi.SSHAuthorizedKeysArgs{Signed: authtest.SignCASet(authtest.CASet("m2", 9, 1, []string{ca}, nil))}
	if err := d.SSHAuthorizedKeys(t.Context(), m2); !errors.Is(err, errCASetUnbound) {
		t.Fatalf("the forged machine's set before any bind: %v", err)
	}
	bindTestMachine(t, d, "m1", 2)
	if err := d.SSHAuthorizedKeys(t.Context(), m2); !errors.Is(err, auth.ErrCASetWrongMachine) || platform.writes != 0 {
		t.Fatalf("the forged machine's set after the bind: %v writes %d", err, platform.writes)
	}
	if err := d.SSHAuthorizedKeys(t.Context(), adminapi.SSHAuthorizedKeysArgs{Signed: authtest.SignCASet(authtest.CASet("m1", 2, 1, []string{ca}, nil))}); err != nil {
		t.Fatalf("the bound machine's set: %v", err)
	}
	if pin := caSetPin(t); pin != (auth.CASetRecord{MachineID: "m1", Generation: 2, Version: 1}) {
		t.Fatalf("pin %+v", pin)
	}
}
