//go:build windows

package inbox

import (
	"errors"
	"os"

	"golang.org/x/sys/windows"
)

func currentUserSID() (*windows.SID, error) {
	user, err := windows.GetCurrentThreadEffectiveToken().GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil || !user.User.Sid.IsValid() {
		return nil, errors.New("cannot resolve current Windows user SID")
	}
	return user.User.Sid, nil
}

func inboxSDDL(sid *windows.SID) string {
	if sid.String() == "S-1-5-18" {
		return "D:P(A;OICI;FA;;;SY)"
	}
	return "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;" + sid.String() + ")"
}

// secureInboxPath makes a folder private to the current user and SYSTEM where the volume allows it.
// EnsurePath treats a failure as advisory: the user's own folder setup is never a reason to refuse.
func secureInboxPath(path string) error {
	sid, err := currentUserSID()
	if err != nil {
		return err
	}
	descriptor, err := windows.SecurityDescriptorFromString(inboxSDDL(sid))
	if err != nil {
		return err
	}
	absolute, err := descriptor.ToAbsolute()
	if err != nil {
		return err
	}
	dacl, _, err := absolute.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT,
		windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION,
		sid, nil, dacl, nil)
}
