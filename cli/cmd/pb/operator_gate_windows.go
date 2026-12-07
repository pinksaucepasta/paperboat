package main

import (
	"errors"
	"io/fs"
	"os"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowsopenssh"
	"github.com/spf13/cobra"
	"golang.org/x/sys/windows"
)

// Seams for tests: the installation root, the protected install record's owner SID, the caller, and SID → name.
var (
	windowsInstallRoot = hostinstall.WindowsProgramDataRoot
	windowsOwnerSID    = func() (string, error) {
		if windowsopenssh.InstalledOwnerSID == nil {
			return "", nil
		}
		return windowsopenssh.InstalledOwnerSID()
	}
	windowsCaller = func() (sid string, elevated bool, err error) {
		token := windows.GetCurrentProcessToken()
		account, err := token.GetTokenUser()
		if err != nil {
			return "", false, err
		}
		return account.User.Sid.String(), token.IsElevated(), nil
	}
	windowsOperatorMarker = hostinstall.ReadWindowsOperatorMarker
	windowsAccountName    = func(sidText string) string {
		sid, err := windows.StringToSid(sidText)
		if err != nil {
			return sidText
		}
		name, domain, _, err := sid.LookupAccount("")
		if err != nil || name == "" {
			return sidText
		}
		if domain != "" {
			return domain + `\` + name
		}
		return name
	}
)

// enforceOperatorGate runs before any sign-in, server call, file write or daemon dial. On a computer with a system
// install only the installed owner and an elevated administrator may use commands that need the daemon or the
// enrollment. The install record is readable only by SYSTEM, Administrators and the owner, so another account that
// cannot read it is not the owner.
func enforceOperatorGate(command *cobra.Command) error {
	if !operatorGateApplies(command) && !operatorGateIsInstall(command) {
		return nil
	}
	if _, err := os.Lstat(windowsInstallRoot()); err != nil && errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	caller, elevated, err := windowsCaller()
	if err != nil {
		return localArgumentError(operatorGateMessage(""))
	}
	if elevated {
		return nil
	}
	owner, err := windowsOwnerSID()
	switch {
	case err == nil && owner == "":
		return nil // no installation record: first-run flow
	case err == nil && strings.EqualFold(owner, caller):
		return nil
	case err == nil:
		return localArgumentError(operatorGateMessage(windowsAccountName(owner)))
	default: // unreadable or unprovable record: never admit; name the operator from the public marker
		account, markerErr := windowsOperatorMarker()
		if markerErr != nil {
			account = ""
		}
		return localArgumentError(operatorGateMessage(account))
	}
}
