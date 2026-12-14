package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
	"unsafe"

	"golang.org/x/sys/windows"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// Seams for tests: reading a directory's attributes and owner, and asking paperboatd who its login user is.
var (
	operatorStat       = os.Lstat
	operatorOwner      = pathOwner
	operatorLoginUser  = serviceLoginUser
	operatorBaseShared = sharedWithEveryone
)

// installedOperator reports whether this account is the install's login user. Base() must be a real directory (no
// link or junction) owned by SYSTEM or Administrators; its protected DACL lets only SYSTEM, elevated Administrators
// and the login user read it and its owner, and user\ likewise (statedir.Ensure; a filtered token's Administrators
// membership is deny-only). So a non-elevated account that can read user\ is the login user, and one refused access
// is another account, named by paperboatd's status (any local account may ask; "" when the service does not
// answer). One that may list Base() but finds no user\ is the login user too. ErrNotInstalled when Base() is absent;
// anything else untrusted fails closed.
func installedOperator() (self bool, name string, err error) {
	base := operatorSystemBase()
	userDir := filepath.Join(base, "user")
	info, err := operatorStat(base)
	if errors.Is(err, fs.ErrNotExist) {
		return false, "", statedir.ErrNotInstalled
	}
	if err == nil {
		err = realDirectory(base, info)
	}
	var owner *windows.SID
	if err == nil {
		owner, err = operatorOwner(base)
	}
	if err == nil && !owner.IsWellKnown(windows.WinLocalSystemSid) && !owner.IsWellKnown(windows.WinBuiltinAdministratorsSid) {
		err = fmt.Errorf("%s does not belong to SYSTEM or Administrators", base)
	}
	if err == nil {
		info, err = operatorStat(userDir)
		if errors.Is(err, fs.ErrNotExist) {
			// Only an account that may list Base() learns user\ is missing (another is refused): the login user, whose
			// state was lost. It is let in (paperboatd's ensure makes user\ again) instead of locked out (win-diff-1 W8),
			// but only while Base() keeps its protected DACL and root\ is there (an install, not a planted folder).
			return missingUserDir(base)
		}
	}
	if err == nil {
		err = realDirectory(userDir, info)
	}
	switch {
	case errors.Is(err, fs.ErrPermission):
		return false, operatorLoginUser(), nil
	case err != nil:
		return false, "", err
	}
	return true, "", nil
}

// missingUserDir decides for a caller that may list Base() but finds no user\ in it.
func missingUserDir(base string) (bool, string, error) {
	root := filepath.Join(base, "root")
	info, err := operatorStat(root)
	if err == nil {
		err = realDirectory(root, info)
	}
	if err != nil {
		return false, "", fmt.Errorf("%s has neither user\\ nor a usable root\\: %w", base, err)
	}
	shared, err := operatorBaseShared(base)
	if err == nil && shared {
		err = fmt.Errorf("%s lets every user in, so it cannot tell which account the install is for", base)
	}
	if err != nil {
		return false, "", err
	}
	return true, "", nil
}

// sharedWithEveryone reports whether path's DACL allows any access to Users, Authenticated Users, Everyone or
// Interactive: Base()'s protected DACL (statedir.Ensure) grants none of them.
func sharedWithEveryone(path string) (bool, error) {
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil {
		return false, &os.PathError{Op: "read access list", Path: path, Err: err}
	}
	dacl, _, err := descriptor.DACL()
	if err != nil || dacl == nil {
		return true, err // no DACL: everyone has full access
	}
	for index := uint32(0); index < uint32(dacl.AceCount); index++ {
		var ace *windows.ACCESS_ALLOWED_ACE
		if err := windows.GetAce(dacl, index, &ace); err != nil {
			return false, err
		}
		if ace.Header.AceType != windows.ACCESS_ALLOWED_ACE_TYPE {
			continue
		}
		sid := (*windows.SID)(unsafe.Pointer(&ace.SidStart))
		for _, broad := range []windows.WELL_KNOWN_SID_TYPE{windows.WinBuiltinUsersSid, windows.WinAuthenticatedUserSid, windows.WinWorldSid, windows.WinInteractiveSid} {
			if sid.IsWellKnown(broad) {
				return true, nil
			}
		}
	}
	return false, nil
}

func realDirectory(path string, info os.FileInfo) error {
	if !info.IsDir() || info.Mode()&(os.ModeSymlink|os.ModeIrregular) != 0 {
		return fmt.Errorf("%s is not a directory (a link or a file is in its place)", path)
	}
	return nil
}

func pathOwner(path string) (*windows.SID, error) {
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return nil, &os.PathError{Op: "read owner", Path: path, Err: err}
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		return nil, &os.PathError{Op: "read owner", Path: path, Err: err}
	}
	if owner == nil {
		return nil, fmt.Errorf("%s has no owner", path)
	}
	return owner, nil
}

func serviceLoginUser() string {
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	response, err := adminapi.Call(ctx, adminapi.Request{Op: adminapi.OpStatus})
	var status adminapi.Status
	if err != nil || json.Unmarshal(response.Result, &status) != nil {
		return ""
	}
	return status.LoginUser
}
