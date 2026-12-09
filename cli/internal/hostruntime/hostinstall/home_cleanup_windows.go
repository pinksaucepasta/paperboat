//go:build windows

package hostinstall

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/envhook"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"golang.org/x/sys/windows"
)

// CleanUserHome removes what pb created in the calling account's profile, as P5's Unix version does: the shell hook
// (envhook), the SSH config include and pb's managed identity and certificates (managedssh), and the Inbox only when
// it holds no user file. It refuses a profile folder that is a link or that another account owns.
func CleanUserHome() error {
	home, err := os.UserHomeDir()
	if err != nil {
		return err
	}
	home = filepath.Clean(home)
	if err := requireOwnProfile(home); err != nil {
		return err
	}
	var result error
	if _, err := envhook.RemoveFromRCFiles(home); err != nil {
		result = errors.Join(result, fmt.Errorf("shell hook: %w", err))
	}
	if _, err := managedssh.UninstallOpenSSHConfig(home, 0); err != nil {
		result = errors.Join(result, fmt.Errorf("SSH config include: %w", err))
	}
	if err := errors.Join(managedssh.UninstallManagedIdentityPublicKey(home, 0), managedssh.UninstallManagedCertificates(home, 0)); err != nil {
		result = errors.Join(result, fmt.Errorf("SSH identity: %w", err))
	}
	inbox.Settle([]string{filepath.Join(home, "Paperboat", "Inbox")}) // a non-empty Inbox stays: it holds received files
	return result
}

// requireOwnProfile accepts a plain folder (no link) owned by this account, SYSTEM or Administrators: never another
// user's profile.
func requireOwnProfile(home string) error {
	handle, err := openWindowsDirectoryNoFollow(home, windows.READ_CONTROL)
	if err != nil {
		return fmt.Errorf("home cleanup refused: %w", err)
	}
	defer windows.CloseHandle(handle)
	descriptor, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		return err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	if owner == nil || !(windows.EqualSid(owner, user.User.Sid) || owner.IsWellKnown(windows.WinLocalSystemSid) || owner.IsWellKnown(windows.WinBuiltinAdministratorsSid)) {
		return fmt.Errorf("home cleanup refused: %s is owned by another account", home)
	}
	return nil
}

// cleanLoginUserHome cleans the login user's profile when this uninstall runs as that account (UAC keeps the account,
// and an administrator's SSH session is the account itself). Another account cannot start a process as the login
// user without SYSTEM's privileges, so its profile is then left as it is, with a note.
func cleanLoginUserHome(install statedir.Install) error {
	if install.SID == "" {
		return nil
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	if !strings.EqualFold(user.User.Sid.String(), install.SID) {
		fmt.Fprintf(os.Stderr, "Left %s's profile as it is (SSH config include, shell hook, Inbox): run pb uninstall as that account to remove them.\n", install.LoginUser)
		return nil
	}
	if err := CleanUserHome(); err != nil {
		return fmt.Errorf("cleaning %s's profile: %w", install.LoginUser, err)
	}
	return nil
}
