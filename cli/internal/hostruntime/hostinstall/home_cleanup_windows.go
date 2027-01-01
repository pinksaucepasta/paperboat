//go:build windows

package hostinstall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/envhook"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/privateproxyconfig"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/inbox"
	"github.com/pinksaucepasta/paperboat/cli/internal/managedssh"
	"golang.org/x/sys/windows"
)

// CleanUserHome removes what pb created in the calling account's profile, as the Unix version does: the shell hook
// (envhook), pb's unchanged skill for AI agents (agentskill), the SSH config include and pb's managed identity and certificates (managedssh), and the Inbox only when
// it holds no user file. It refuses a profile folder that is a link or that another account owns.
func CleanUserHome() error {
	home, err := windowsProfileDir()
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
	if err := removeAgentSkill(home); err != nil {
		result = errors.Join(result, fmt.Errorf("skill for AI agents: %w", err))
	}
	if _, err := managedssh.UninstallOpenSSHConfig(home, 0); err != nil {
		result = errors.Join(result, fmt.Errorf("SSH config include: %w", err))
	}
	if err := errors.Join(managedssh.UninstallManagedIdentityPublicKey(home, 0), managedssh.UninstallManagedCertificates(home, 0)); err != nil {
		result = errors.Join(result, fmt.Errorf("SSH identity: %w", err))
	}
	proxyCtx, cancelProxy := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancelProxy()
	if err := privateproxyconfig.Restore(proxyCtx, statedir.RuntimeDir()); err != nil {
		result = errors.Join(result, fmt.Errorf("Windows proxy setting (turn off \"Use setup script\" in Windows Settings > Network & internet > Proxy): %w", err))
	}
	received, err := inbox.DefaultPath()
	if err != nil {
		return errors.Join(result, err)
	}
	inbox.Settle([]string{received}) // a non-empty Inbox stays: it holds received files
	return result
}

// windowsProfileDir is the calling account's profile folder from its token, never USERPROFILE. A variable for tests.
var windowsProfileDir = func() (string, error) { return windows.GetCurrentProcessToken().GetUserProfileDirectory() }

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
// and an administrator's SSH logon is the account itself). The cleanup runs as `pb daemon __userdir home-cleanup`
// under an unelevated copy of this token (Administrators deny-only, no privileges, medium integrity): the profile
// is the user's to change, so a link planted there must not get an administrator's write or delete. Another account
// cannot start a process as the login user without SYSTEM's privileges, so its profile is left with a note.
func cleanLoginUserHome(ctx context.Context, install statedir.Install) error {
	if install.SID == "" {
		return nil
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return err
	}
	if !strings.EqualFold(user.User.Sid.String(), install.SID) {
		fmt.Fprintf(os.Stderr, "Left %s's profile as it is (SSH config include, shell hook, proxy setting, Inbox): run pb uninstall as that account to remove them.\n", install.LoginUser)
		return nil
	}
	executable, err := os.Executable()
	if err != nil {
		return err
	}
	if _, err := runUnelevated(ctx, executable, "daemon", "__userdir", "home-cleanup"); err != nil {
		return fmt.Errorf("cleaning %s's profile: %w", install.LoginUser, err)
	}
	return nil
}

// LoginUserOutput runs the installed pb with args as the login user and returns its output. An elevated install under
// another account cannot become that user without SYSTEM's privileges, so it is refused.
func LoginUserOutput(ctx context.Context, executable string, args ...string) ([]byte, error) {
	install, err := statedir.ReadInstall()
	if err != nil {
		return nil, err
	}
	user, err := windows.GetCurrentProcessToken().GetTokenUser()
	if err != nil {
		return nil, err
	}
	if install.SID == "" || !strings.EqualFold(user.User.Sid.String(), install.SID) {
		return nil, fmt.Errorf("this account is not the login user %s", install.LoginUser)
	}
	return runUnelevated(ctx, executable, args...)
}

// runUnelevated runs executable with args under unelevatedToken, bounded to 30 seconds.
func runUnelevated(ctx context.Context, executable string, args ...string) ([]byte, error) {
	token, err := unelevatedToken()
	if err != nil {
		return nil, err
	}
	defer token.Close()
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	// hidden: HideWindow in the SysProcAttr on the next line.
	command := exec.CommandContext(ctx, executable, args...)
	command.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token), HideWindow: true}
	command.WaitDelay = 2 * time.Second
	output, err := command.CombinedOutput()
	if err != nil {
		detail := strings.TrimSpace(string(output))
		if len(detail) > 256 {
			detail = detail[:256]
		}
		return nil, fmt.Errorf("%w (%s)", err, detail)
	}
	return output, nil
}

// StartUnelevated starts executable with the exact command line, in this process's own (hidden) console, under unelevatedToken, and does not wait for
// it. It runs in the system directory, so it holds no folder of ours.
func StartUnelevated(executable, commandLine string) error {
	token, err := unelevatedToken()
	if err != nil {
		return err
	}
	defer token.Close()
	// hidden: it shares this process's console; with a new one (CREATE_NO_WINDOW) this token fails to start (0xC0000142).
	command := exec.Command(executable)
	command.Dir = filepath.Dir(executable)
	command.SysProcAttr = &syscall.SysProcAttr{Token: syscall.Token(token), CmdLine: commandLine, HideWindow: true}
	if err := command.Start(); err != nil {
		return err
	}
	return command.Process.Release()
}

var procCreateRestrictedToken = windows.NewLazySystemDLL("advapi32.dll").NewProc("CreateRestrictedToken")

// unelevatedToken is this process's token with Administrators deny-only, every privilege but SeChangeNotify
// removed (LUA_TOKEN | DISABLE_MAX_PRIVILEGE), medium integrity and the user as the default owner: what the same
// account has without UAC elevation. CreateProcessAsUser accepts a restricted copy of the caller's own token without
// SeAssignPrimaryTokenPrivilege.
func unelevatedToken() (windows.Token, error) {
	var own windows.Token
	if err := windows.OpenProcessToken(windows.CurrentProcess(), windows.TOKEN_DUPLICATE|windows.TOKEN_QUERY|windows.TOKEN_ASSIGN_PRIMARY|windows.TOKEN_ADJUST_DEFAULT, &own); err != nil {
		return 0, err
	}
	defer own.Close()
	administrators, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		return 0, err
	}
	const disableMaxPrivilege, luaToken = 0x1, 0x4
	disable := windows.SIDAndAttributes{Sid: administrators}
	var restricted windows.Token
	if result, _, err := procCreateRestrictedToken.Call(uintptr(own), disableMaxPrivilege|luaToken, 1, uintptr(unsafe.Pointer(&disable)), 0, 0, 0, 0, uintptr(unsafe.Pointer(&restricted))); result == 0 {
		return 0, fmt.Errorf("CreateRestrictedToken: %w", err)
	}
	medium, err := windows.CreateWellKnownSid(windows.WinMediumLabelSid)
	if err != nil {
		restricted.Close()
		return 0, err
	}
	label := windows.Tokenmandatorylabel{Label: windows.SIDAndAttributes{Sid: medium, Attributes: windows.SE_GROUP_INTEGRITY}}
	if err := windows.SetTokenInformation(restricted, windows.TokenIntegrityLevel, (*byte)(unsafe.Pointer(&label)), label.Size()); err != nil {
		restricted.Close()
		return 0, fmt.Errorf("setting medium integrity: %w", err)
	}
	user, err := restricted.GetTokenUser()
	if err != nil {
		restricted.Close()
		return 0, err
	}
	owner := struct{ Owner *windows.SID }{user.User.Sid}
	if err := windows.SetTokenInformation(restricted, windows.TokenOwner, (*byte)(unsafe.Pointer(&owner)), uint32(unsafe.Sizeof(owner))); err != nil {
		restricted.Close()
		return 0, fmt.Errorf("setting the token owner: %w", err)
	}
	return restricted, nil
}
