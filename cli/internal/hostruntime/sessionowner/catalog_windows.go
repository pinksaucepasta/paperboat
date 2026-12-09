//go:build windows

package sessionowner

import (
	"errors"
	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
	"os"
	"path/filepath"
)

func rejectCatalogReparse(path string) error {
	for current := path; ; current = filepath.Dir(current) {
		attrs, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(current))
		if err != nil {
			return catalogFailure(err)
		}
		if attrs&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			return ErrInvalid
		}
		if filepath.Dir(current) == current {
			break
		}
	}
	return nil
}
func catalogDirectoryDACL(sid string) string {
	return "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;0x1200a9;;;" + sid + ")"
}

// ownerDescriptorDACL is the DACL of a file the login user owns: full control for that user, SYSTEM and
// Administrators only (atomicfile's default for the current user).
func ownerDescriptorDACL(sid string) string {
	return "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + sid + ")"
}

// custody accepts a path owned by SYSTEM with systemDACL, or one owned by the login user sid with ownerDACL: the
// sessions process publishes its catalog as the login user (contract B8). Any other owner or DACL, or a reparse
// point anywhere on the path, is refused.
func custody(path, sid, systemDACL, ownerDACL string) error {
	if err := rejectCatalogReparse(path); err != nil {
		return err
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return err
	}
	login, err := windows.StringToSid(sid)
	if err != nil {
		return errors.Join(ErrInvalid, err)
	}
	for _, rule := range []struct {
		owner *windows.SID
		dacl  string
	}{{system, systemDACL}, {login, ownerDACL}} {
		owner, err := windowssecurity.CheckOwnerMatchesSID(path, rule.owner)
		if err != nil {
			return err
		}
		if !owner {
			continue
		}
		if acl, err := windowssecurity.CheckProtectedDACLMatches(path, rule.dacl); err != nil || acl {
			return err
		}
	}
	return ErrInvalid
}

func checkCatalogRoot(path, sid string) error {
	if sid == "" {
		return ErrInvalid
	}
	info, err := os.Stat(path)
	if err != nil {
		return err
	}
	if !info.IsDir() {
		return ErrInvalid
	}
	return custody(path, sid, catalogDirectoryDACL(sid), windowssecurity.OwnerFullControlDirectoryDACL(sid))
}

// asOwner runs a change to d's files: the login user owns its own files without a privilege (the sessions process
// runs as that user); another process, SYSTEM, needs SeRestorePrivilege to make them owned by that user.
func asOwner(d Descriptor, operation func() error) error {
	if currentAccount(d) {
		return operation()
	}
	return windowssecurity.WithRestorePrivilege(operation)
}

// prepareSessionsCatalog makes the sessions catalog the login user's own directory, readable by no other account.
func prepareSessionsCatalog(d Descriptor) error {
	root := SessionsCatalogRoot()
	if err := os.MkdirAll(root, 0o700); err != nil {
		return err
	}
	if err := rejectCatalogReparse(root); err != nil {
		return err
	}
	if checkCatalogRoot(root, d.OwnerSID) == nil {
		return nil
	}
	if err := asOwner(d, func() error {
		return applyCatalogSecurity(root, "O:"+d.OwnerSID+windowssecurity.OwnerFullControlDirectoryDACL(d.OwnerSID))
	}); err != nil {
		return err
	}
	return checkCatalogRoot(root, d.OwnerSID)
}

func writeSessionsDescriptor(path string, body []byte, d Descriptor) error {
	return asOwner(d, func() error {
		return atomicfile.Write(path, body, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1, SecurityDescriptor: "O:" + d.OwnerSID + ownerDescriptorDACL(d.OwnerSID)})
	})
}

func setCatalogSecurity(path, sddl string) error {
	return windowssecurity.WithRestorePrivilege(func() error { return applyCatalogSecurity(path, sddl) })
}

func applyCatalogSecurity(path, sddl string) error {
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		return err
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, owner, nil, dacl, nil)
}
func prepareCatalogRoot(path string, d Descriptor) error {
	if err := checkCatalogRoot(filepath.Dir(path), d.OwnerSID); err != nil {
		return err
	}
	created := false
	if err := os.Mkdir(path, 0700); err == nil {
		created = true
	} else if !errors.Is(err, os.ErrExist) {
		return err
	}
	if !created {
		return checkCatalogRoot(path, d.OwnerSID)
	}
	if err := rejectCatalogReparse(path); err != nil {
		return err
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return err
	}
	owner, err := windowssecurity.CheckOwnerMatchesSID(path, system)
	if err != nil {
		return err
	}
	if !owner {
		admins, e := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
		if e != nil {
			return e
		}
		administrative, e := windowssecurity.CheckOwnerMatchesSID(path, admins)
		if e != nil {
			return e
		}
		if !administrative {
			return ErrInvalid
		}
	}
	if err := setCatalogSecurity(path, "O:SY"+catalogDirectoryDACL(d.OwnerSID)); err != nil {
		return err
	}
	return checkCatalogRoot(path, d.OwnerSID)
}
func writeCatalogDescriptor(path string, body []byte, d Descriptor) error {
	return windowssecurity.WithRestorePrivilege(func() error {
		return atomicfile.Write(path, body, atomicfile.Options{Mode: 0644, OwnerUID: -1, OwnerGID: -1, SecurityDescriptor: "O:SYD:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;" + d.OwnerSID + ")"})
	})
}
func verifyCatalogExecutable(d Descriptor) error {
	if err := rejectCatalogReparse(d.Executable); err != nil {
		return err
	}
	system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err != nil {
		return err
	}
	owner, err := windowssecurity.CheckOwnerMatchesSID(d.Executable, system)
	if err != nil {
		return err
	}
	acl, err := windowssecurity.CheckProtectedDACLMatches(d.Executable, "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;"+d.OwnerSID+")")
	if err != nil {
		return err
	}
	if !owner || !acl {
		return ErrInvalid
	}
	return d.Source.Verify(d.Executable)
}
func prepareCatalogCapability(d Descriptor) error {
	if err := rejectCatalogReparse(d.RuntimeRoot); err != nil {
		return err
	}
	sid, err := windows.StringToSid(d.OwnerSID)
	if err != nil {
		return err
	}
	owner, err := windowssecurity.CheckOwnerMatchesSID(d.RuntimeRoot, sid)
	if err != nil {
		return err
	}
	acl, err := windowssecurity.CheckProtectedDACLMatches(d.RuntimeRoot, windowssecurity.OwnerFullControlDirectoryDACL(d.OwnerSID))
	if err != nil {
		return err
	}
	if !owner || !acl {
		return ErrInvalid
	}

	for _, path := range []string{filepath.Dir(d.PrivateRoot()), d.PrivateRoot()} {
		if err := os.Mkdir(path, 0700); err != nil && !errors.Is(err, os.ErrExist) {
			return err
		}
		if err := rejectCatalogReparse(path); err != nil {
			return err
		}
		sid, err := windows.StringToSid(d.OwnerSID)
		if err != nil {
			return err
		}
		current, err := windowssecurity.CheckOwnerMatchesSID(path, sid)
		if err != nil {
			return err
		}
		system, err := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
		if err != nil {
			return err
		}
		privileged, err := windowssecurity.CheckOwnerMatchesSID(path, system)
		if err != nil {
			return err
		}
		admins, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
		if err != nil {
			return err
		}
		administrative, err := windowssecurity.CheckOwnerMatchesSID(path, admins)
		if err != nil {
			return err
		}
		if !current && !privileged && !administrative {
			return ErrInvalid
		}
		if err := asOwner(d, func() error {
			return applyCatalogSecurity(path, "O:"+d.OwnerSID+windowssecurity.OwnerFullControlDirectoryDACL(d.OwnerSID))
		}); err != nil {
			return err
		}
	}
	private := "O:" + d.OwnerSID + ownerDescriptorDACL(d.OwnerSID)
	for _, path := range []string{d.TokenPath(), filepath.Join(d.PrivateRoot(), "owner.lock")} {
		if _, err := os.Lstat(path); err == nil {
			file, err := openPrivate(path, false)
			if err != nil {
				return err
			}
			validation := validatePrivate(file, path, d)
			closeErr := file.Close()
			if err := errors.Join(validation, closeErr); err != nil {
				return err
			}
			if path == d.TokenPath() {
				if _, err := ReadCapability(d); err != nil {
					return err
				}
			}
			continue
		} else if !errors.Is(err, os.ErrNotExist) {
			return err
		}
		var body []byte
		if path == d.TokenPath() {
			var err error
			body, err = newCapability()
			if err != nil {
				return err
			}
		}
		if err := asOwner(d, func() error {
			return atomicfile.Write(path, body, atomicfile.Options{Mode: 0600, OwnerUID: -1, OwnerGID: -1, SecurityDescriptor: private})
		}); err != nil {
			return err
		}
	}
	return nil
}
