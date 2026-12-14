//go:build windows

package hostruntimecmd

import (
	"os/user"
	"strings"
	"testing"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// An installation is for one account: another administrator's elevated pb install (or pair) is refused with the
// account it is for, the login user's own elevated run goes on (SID compared without case), and a computer without
// Paperboat takes anyone. The caller's SID comes from its token, so elevation changes nothing here.
func TestInstallIsRefusedForAnotherAccount(t *testing.T) {
	const alice, bob = "S-1-5-21-1111111111-2222222222-3333333333-1001", "S-1-5-21-1111111111-2222222222-3333333333-1002"
	previous := windowsReadInstall
	t.Cleanup(func() { windowsReadInstall = previous })
	windowsReadInstall = func() (statedir.Install, error) {
		return statedir.Install{LoginUser: `PC\alice`, SID: alice}, nil
	}
	err := checkInstallAccount(bob)
	if err == nil || !strings.Contains(err.Error(), `installed for PC\alice; run this signed in to Windows as that account`) {
		t.Fatalf("bob's install: %v", err)
	}
	for _, sid := range []string{alice, strings.ToLower(alice)} {
		if err := checkInstallAccount(sid); err != nil {
			t.Fatalf("alice's install (%s): %v", sid, err)
		}
	}
	windowsReadInstall = func() (statedir.Install, error) { return statedir.Install{}, statedir.ErrNotInstalled }
	if err := checkInstallAccount(bob); err != nil {
		t.Fatalf("install on a computer without Paperboat: %v", err)
	}
}

// The login user is the account signed in to the Windows session, not the administrator whose credentials elevated
// pb over that person's shoulder: with another account in the session, install and pair are for that account (SID and
// profile home), and an installation of the elevating account is refused. Without a session user (an SSH logon) it
// is the account that ran pb. The machine's built-in Guest stands in for the person at the screen.
func TestInstallAccountIsTheSessionUser(t *testing.T) {
	previousSession, previousRead := windowsSessionUser, windowsReadInstall
	t.Cleanup(func() { windowsSessionUser, windowsReadInstall = previousSession, previousRead })
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	guestSID, err := windows.StringToSid(current.Uid[:strings.LastIndex(current.Uid, "-")] + "-501")
	if err != nil {
		t.Fatal(err)
	}
	name, domain, _, err := guestSID.LookupAccount("")
	if err != nil {
		t.Skipf("this test account's domain has no Guest account to stand in: %v", err)
	}
	session := domain + `\` + name
	windowsSessionUser = func() (string, error) { return session, nil }
	windowsReadInstall = func() (statedir.Install, error) { return statedir.Install{}, statedir.ErrNotInstalled }
	account, sid, home, err := windowsInstallAccount()
	if err != nil || !strings.EqualFold(account, session) || sid != guestSID.String() || home == "" || strings.EqualFold(home, current.HomeDir) {
		t.Fatalf("session user %s: account %q, SID %q, home %q, %v", session, account, sid, home, err)
	}
	windowsReadInstall = func() (statedir.Install, error) {
		return statedir.Install{LoginUser: current.Username, SID: current.Uid}, nil
	}
	if _, _, _, err := windowsInstallAccount(); err == nil || !strings.Contains(err.Error(), "installed for "+current.Username) {
		t.Fatalf("the elevating account's installation was taken over by the session user: %v", err)
	}
	windowsSessionUser = func() (string, error) { return "", nil }
	account, sid, home, err = windowsInstallAccount()
	if err != nil || account != current.Username || sid != current.Uid || home != current.HomeDir {
		t.Fatalf("no session user: account %q, SID %q, home %q, %v", account, sid, home, err)
	}
}
