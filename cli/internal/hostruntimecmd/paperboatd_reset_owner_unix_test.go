//go:build linux || darwin

package hostruntimecmd

import (
	"bytes"
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/adminclient"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// wipingPlatform runs the real user/ wipe and ensure (pb daemon __userdir), so a reset deletes what it deletes in
// production.
type wipingPlatform struct{ *sshPlatform }

func (p wipingPlatform) RunUserDir(ctx context.Context, record statedir.Install, op string, input []byte) ([]byte, error) {
	p.record("userdir " + op)
	switch op {
	case "wipe":
		return nil, statedir.UserDirWipe()
	case "ensure":
		return nil, statedir.UserDirEnsure()
	}
	return nil, errors.New("unexpected userdir op " + op)
}

// P-05's successor: the CLI gate is gone; who may act is the install record (roles) and the owner pin, both in
// root/. pb reset by the login user wipes only user/: the record still names alice and the pin is byte-for-byte
// the same, so alice keeps working (her owner's sets apply, she re-binds after pb login) and every other account
// stays refused with the sentence naming alice. Before, reset left residue that opened the computer to everyone.
func TestResetKeepsTheLoginUserAndTheOwnerPin(t *testing.T) {
	d, ssh := sshKeysTestPaperboatd(t)
	platform := wipingPlatform{ssh}
	d.platform = platform
	if err := statedir.WriteInstall(d.current()); err != nil {
		t.Fatal(err)
	}
	signIn := filepath.Join(statedir.UserDir(), "config", "config.json")
	if err := os.MkdirAll(statedir.UserDir(), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := statedir.UserDirEnsure(); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(signIn, []byte(`{}`), 0o600); err != nil {
		t.Fatal(err)
	}
	ca := testSSHCA(t)
	bindTestOwner(t, d, "owner")
	if err := d.SSHAuthorizedKeys(t.Context(), ownedSet("owner", "m1", 1, 1, []string{ca}, nil)); err != nil {
		t.Fatal(err)
	}
	install, pin := readRoot(t, statedir.InstallFile()), readRoot(t, caSetAppliedFile())

	if !adminapi.Allowed(adminapi.OpReset, adminapi.RoleUser) {
		t.Fatal("the login user may not reset")
	}
	if err := d.Reset(t.Context(), adminapi.ResetArgs{}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(signIn); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("reset kept user/ state: %v", err)
	}
	if got := readRoot(t, statedir.InstallFile()); !bytes.Equal(got, install) {
		t.Fatalf("reset changed the install record:\n%s\nwant\n%s", got, install)
	}
	if got := readRoot(t, caSetAppliedFile()); !bytes.Equal(got, pin) {
		t.Fatalf("reset changed the owner pin:\n%s\nwant\n%s", got, pin)
	}
	if record, err := statedir.ReadInstall(); err != nil || record.LoginUser != "alice" || d.LoginUser() != "alice" {
		t.Fatalf("after reset the login user is %q (record %+v, %v)", d.LoginUser(), record, err)
	}

	// alice keeps working: her owner's next set applies, and her pb login binds the owner again.
	if err := d.SSHAuthorizedKeys(t.Context(), ownedSet("owner", "m1", 1, 2, []string{ca}, nil)); err != nil {
		t.Fatalf("the owner's set after reset: %v", err)
	}
	bindTestOwner(t, d, "owner")

	// Another account (RoleOther) is still refused, with the sentence naming alice and no elevation offered.
	for name, op := range map[string]adminapi.Op{
		"reset": adminapi.OpReset, "service stop": adminapi.OpOffline, "update": adminapi.OpUpdateNow, "bind-owner": adminapi.OpBindOwner,
	} {
		if !adminapi.Allowed(op, adminapi.RoleUser) || adminapi.Allowed(op, adminapi.RoleOther) {
			t.Fatalf("%s: the login user allowed %v, another account allowed %v", name,
				adminapi.Allowed(op, adminapi.RoleUser), adminapi.Allowed(op, adminapi.RoleOther))
		}
		escalator := adminclient.Escalator{
			Call: func(context.Context, adminapi.Request) (adminapi.Response, error) {
				return adminapi.Response{}, &adminapi.RoleError{Need: adminapi.Required[op], LoginUser: d.LoginUser()}
			},
			Interactive: func() bool { return true },
		}
		_, err := escalator.Do(t.Context(), adminapi.Request{Op: op})
		var refusal *adminclient.Refusal
		if !errors.As(err, &refusal) || refusal.Message != adminclient.OtherAccountMessage("alice") {
			t.Fatalf("%s by another account: %v", name, err)
		}
	}
}

func readRoot(t *testing.T, path string) []byte {
	t.Helper()
	data, err := statedir.ReadRootFile(path, 64<<10)
	if err != nil {
		t.Fatal(err)
	}
	return data
}
