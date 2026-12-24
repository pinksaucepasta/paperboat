//go:build windows

package hostinstall

import (
	"context"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	"github.com/adrg/xdg"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"golang.org/x/sys/windows"
)

func useProfile(t *testing.T, dir string) {
	previous, previousDownloads := windowsProfileDir, xdg.UserDirs.Download
	windowsProfileDir = func() (string, error) { return dir, nil }
	xdg.UserDirs.Download = filepath.Join(dir, "Downloads")
	t.Cleanup(func() { windowsProfileDir, xdg.UserDirs.Download = previous, previousDownloads })
}

// The home cleanup of an elevated uninstall runs without the administrator's rights: a link the user planted in the
// profile gets no more than the user could do anyway.
func TestUnelevatedTokenDropsAdministrators(t *testing.T) {
	token, err := unelevatedToken()
	if err != nil {
		t.Fatal(err)
	}
	defer token.Close()
	if token.IsElevated() {
		t.Fatal("the cleanup token is elevated")
	}
	administrators, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	var impersonation windows.Token
	if err := windows.DuplicateTokenEx(token, windows.TOKEN_QUERY, nil, windows.SecurityIdentification, windows.TokenImpersonation, &impersonation); err != nil {
		t.Fatal(err)
	}
	defer impersonation.Close()
	if member, err := impersonation.IsMember(administrators); err != nil || member {
		t.Fatalf("the cleanup token acts as an administrator: %v %v", member, err)
	}
	user, err := token.GetTokenUser()
	own, ownErr := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil || ownErr != nil || !windows.EqualSid(user.User.Sid, own.User.Sid) {
		t.Fatalf("the cleanup token is another account: %v %v", err, ownErr)
	}
}

func TestCleanUserHomeRemovesAnEmptyInboxAndKeepsReceivedFiles(t *testing.T) {
	home := t.TempDir()
	useProfile(t, home)
	if err := os.MkdirAll(filepath.Join(inbox.DefaultBelow(home), "from-laptop"), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := CleanUserHome(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Lstat(inbox.DefaultBelow(home)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("empty Inbox kept: %v", err)
	}
	file := filepath.Join(inbox.DefaultBelow(home), "report.pdf")
	if err := os.MkdirAll(filepath.Dir(file), 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(file, []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := CleanUserHome(); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(file); err != nil {
		t.Fatalf("a received file was removed: %v", err)
	}
}

func TestCleanUserHomeRefusesALinkedProfile(t *testing.T) {
	base := t.TempDir()
	target, link := filepath.Join(base, "real"), filepath.Join(base, "link")
	if err := os.MkdirAll(inbox.DefaultBelow(target), 0o700); err != nil {
		t.Fatal(err)
	}
	if output, err := exec.Command("cmd", "/c", "mklink", "/J", link, target).CombinedOutput(); err != nil {
		t.Fatalf("mklink: %v %s", err, output)
	}
	useProfile(t, link)
	if err := CleanUserHome(); err == nil {
		t.Fatal("a profile that is a junction was cleaned")
	}
	if _, err := os.Stat(inbox.DefaultBelow(target)); err != nil {
		t.Fatalf("the junction's target was cleaned: %v", err)
	}
}

func TestLoginUserHomeOfAnotherAccountIsLeftAlone(t *testing.T) {
	home := t.TempDir()
	useProfile(t, home)
	inboxDir := inbox.DefaultBelow(home)
	if err := os.MkdirAll(inboxDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := cleanLoginUserHome(context.Background(), statedir.Install{LoginUser: "other", SID: "S-1-5-21-1-2-3-1001"}); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(inboxDir); err != nil {
		t.Fatalf("another account's profile was touched: %v", err)
	}
}
