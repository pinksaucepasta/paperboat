//go:build windows

package windowsopenssh

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

// stateDirectoryDACL is ssh\ and its folders: SYSTEM and Administrators full, the owner may list and read (it reaches
// sshd_config's owner-read ACE and service.log), inherited by what is created inside. Every file Paperboat keeps
// there also sets its own protected descriptor.
func stateDirectoryDACL(ownerSID string) string {
	if ownerSID == "S-1-5-18" {
		return "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)" // unattended qualification: SYSTEM already has full control
	}
	return "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;" + ownerSID + ")"
}

// prepareStateDirectories creates ssh\, hostkeys\, logs\ and authorized_keys\ and gives each, by a handle that never
// follows a reparse point, an owner of SYSTEM or Administrators and stateDirectoryDACL. They used to be bare
// MkdirAll folders whose access list was whatever the creating token's default was: an elevated installer left the
// owner unable to traverse ssh\, a SYSTEM repair left administrators unable to write it.
func prepareStateDirectories(stateRoot, ownerSID string) error {
	if !validOwnerSID(ownerSID) {
		return ErrInvalidConfig
	}
	sddl := stateDirectoryDACL(ownerSID)
	for _, path := range []string{stateRoot, filepath.Join(stateRoot, "hostkeys"), filepath.Join(stateRoot, "logs"), filepath.Join(stateRoot, "authorized_keys")} {
		// Restore privilege opens a folder a SYSTEM repair left SYSTEM-only, for an elevated administrator too.
		if err := windowssecurity.WithRestorePrivilege(func() error { return prepareStateDirectory(path, sddl) }); err != nil {
			return operationFailure("could not secure the managed OpenSSH folder "+path, ErrInstallFailed, err)
		}
	}
	return nil
}

func prepareStateDirectory(path, sddl string) error {
	if err := os.Mkdir(path, 0o700); err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	handle, err := windows.CreateFile(windows.StringToUTF16Ptr(path), windows.READ_CONTROL|windows.WRITE_DAC|windows.WRITE_OWNER,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("%s is not a plain directory (a link or a file is in its place)", path)
	}
	descriptor, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		return err
	}
	information := windows.SECURITY_INFORMATION(windows.DACL_SECURITY_INFORMATION | windows.PROTECTED_DACL_SECURITY_INFORMATION)
	wanted := sddl
	if !statedir.TrustedWindowsOwner(owner) {
		// An elevated administrator's folder may be owned by the person ("object creator" owner policy); only an
		// administrator can create in Base, so the folder goes to Administrators like the installer's own.
		information |= windows.OWNER_SECURITY_INFORMATION
		wanted = "O:BA" + sddl
	}
	security, err := windows.SecurityDescriptorFromString(wanted)
	if err != nil {
		return err
	}
	// SetKernelObjectSecurity does not propagate: files inside keep the descriptors Paperboat set on them.
	return windows.SetKernelObjectSecurity(handle, information, security)
}
