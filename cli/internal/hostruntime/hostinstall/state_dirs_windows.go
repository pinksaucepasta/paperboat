//go:build windows

package hostinstall

import (
	"encoding/binary"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"unicode/utf16"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"golang.org/x/sys/windows"
)

// The state directories' DACLs (protected: nothing inherited from ProgramData).
//
//	Base   SYSTEM + Administrators full; the login user may list and traverse (to reach user\)
//	root\  SYSTEM + Administrators only (inherited by its contents)
//	run\   the same as root\ (Windows uses named pipes; the directory only exists for statedir.RunDir())
//	user\  SYSTEM + Administrators + the login user, full, inherited by what is created inside
func windowsBaseDACL(userSID string) string {
	return "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;" + userSID + ")"
}

func windowsRootDACL() string { return "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)" }

func windowsUserDACL(userSID string) string {
	return "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;OICI;FA;;;" + userSID + ")"
}

func validWindowsSID(value string) bool {
	sid, err := windows.StringToSid(value)
	return err == nil && sid != nil && sid.IsValid() && sid.String() == value
}

// PrepareWindowsStateDirs creates Base, root\, root\update, root\logs, run\ and user\ and sets each one's DACL by
// handle, opened without following a reparse point; it refuses a reparse point or non-directory in their place.
// Nothing inside user\ is opened (amendment B8): its new ACE reaches what the login user creates there by inheritance.
func PrepareWindowsStateDirs(install statedir.Install) error {
	if !validWindowsSID(install.SID) {
		return fmt.Errorf("%w: the install record has no valid Windows SID", ErrInvalidRequest)
	}
	for _, item := range []struct{ path, dacl string }{
		{statedir.Base(), windowsBaseDACL(install.SID)},
		{statedir.RootDir(), windowsRootDACL()},
		{statedir.UpdateDir(), windowsRootDACL()},
		{filepath.Join(statedir.RootDir(), "logs"), windowsRootDACL()},
		{statedir.RunDir(), windowsRootDACL()},
		{statedir.UserDir(), windowsUserDACL(install.SID)},
	} {
		if err := ensureWindowsDirectoryDACL(item.path, item.dacl); err != nil {
			return fmt.Errorf("preparing %s: %w", item.path, err)
		}
	}
	return nil
}

func ensureWindowsDirectoryDACL(path, sddl string) error {
	err := os.Mkdir(path, 0o700)
	if err != nil && !errors.Is(err, os.ErrExist) {
		return err
	}
	created := err == nil
	access := uint32(windows.READ_CONTROL | windows.WRITE_DAC)
	if created {
		access |= windows.WRITE_OWNER // only to give a folder just created to Administrators
	}
	handle, err := openWindowsDirectoryNoFollow(path, access)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	if err := takeOwnershipIfCreated(handle, path, created); err != nil {
		return err
	}
	return setWindowsHandleDACL(handle, sddl)
}

// takeOwnershipIfCreated refuses an object SYSTEM or Administrators do not own, except one this installer just
// created: an elevated administrator's objects may be owned by the user itself ("object creator" owner policy), so
// those are given to BUILTIN\Administrators (the updater only replaces an administrators-owned pb.exe).
func takeOwnershipIfCreated(handle windows.Handle, path string, created bool) error {
	err := requireTrustedOwner(handle, path)
	if err == nil || !created {
		return err
	}
	administrators, sidErr := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if sidErr != nil {
		return sidErr
	}
	if setErr := windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, administrators, nil, nil, nil); setErr != nil {
		return fmt.Errorf("giving %s to Administrators: %w", path, setErr)
	}
	return nil
}

// CheckWindowsRootDir reports whether path is a plain directory (not a link) SYSTEM or Administrators own.
func CheckWindowsRootDir(path string) error {
	handle, err := openWindowsDirectoryNoFollow(path, windows.READ_CONTROL)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(handle)
	return requireTrustedOwner(handle, path)
}

// requireTrustedOwner refuses an object SYSTEM or Administrators do not own: users may create folders under
// ProgramData, and an owner keeps WRITE_DAC whatever DACL the installer sets.
func requireTrustedOwner(handle windows.Handle, path string) error {
	descriptor, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return err
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		return err
	}
	if !statedir.TrustedWindowsOwner(owner) {
		return fmt.Errorf("another account owns %s: remove it as an administrator and run the installer again", path)
	}
	return nil
}

// openWindowsDirectoryNoFollow opens path itself (FILE_FLAG_OPEN_REPARSE_POINT) and refuses anything but a plain
// directory.
func openWindowsDirectoryNoFollow(path string, access uint32) (windows.Handle, error) {
	handle, err := windows.CreateFile(windows.StringToUTF16Ptr(path), access, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if err != nil {
		return 0, err
	}
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		windows.CloseHandle(handle)
		return 0, err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		windows.CloseHandle(handle)
		return 0, fmt.Errorf("%s is not a plain directory", path)
	}
	return handle, nil
}

func setWindowsHandleDACL(handle windows.Handle, sddl string) error {
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	dacl, _, err := descriptor.DACL()
	if err != nil {
		return err
	}
	return windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

// ChangeWindowsUserTree gives user\ to another login user (set-user only; paperboatd stopped both children). Every
// directory is enumerated through its own open handle (FileIdBothDirectoryInfo) and every child is opened relative to
// that handle (NtCreateFile with RootDirectory) without following a reparse point, so a name swapped while the walk
// runs cannot redirect it outside user\. Links and junctions are neither followed nor changed, files with more than
// one hard link are skipped (another name may be outside user\), and each object's DACL is replaced: directories get
// the inheritable user DACL, files the same ACEs without inheritance flags.
func ChangeWindowsUserTree(from, to statedir.Install) error {
	if !validWindowsSID(to.SID) {
		return fmt.Errorf("%w: the new login user has no valid Windows SID", ErrInvalidRequest)
	}
	root, err := openWindowsDirectoryNoFollow(statedir.UserDir(), windowsTreeAccess)
	if err != nil {
		return err
	}
	defer windows.CloseHandle(root)
	if err := setWindowsHandleDACL(root, windowsUserDACL(to.SID)); err != nil {
		return err
	}
	return changeWindowsTree(root, to.SID, 0)
}

const (
	maxWindowsUserTreeDepth = 64
	windowsTreeAccess       = windows.READ_CONTROL | windows.WRITE_DAC | windows.FILE_LIST_DIRECTORY | windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE
	// FILE_ID_BOTH_DIR_INFO field offsets (winbase.h): the layout is fixed by the Windows ABI.
	dirInfoNextOffset = 0
	dirInfoAttributes = 56
	dirInfoNameLength = 60
	dirInfoName       = 104
)

// windowsDirEntry is one name in a directory listing.
type windowsDirEntry struct {
	name       string
	attributes uint32
}

// listWindowsDirectory enumerates the open directory handle (FileIdBothDirectoryInfo), without "." and "..".
func listWindowsDirectory(directory windows.Handle) ([]windowsDirEntry, error) {
	buffer := make([]byte, 64<<10)
	class := uint32(windows.FileIdBothDirectoryRestartInfo)
	var entries []windowsDirEntry
	for {
		err := windows.GetFileInformationByHandleEx(directory, class, &buffer[0], uint32(len(buffer)))
		if errors.Is(err, windows.ERROR_NO_MORE_FILES) {
			return entries, nil
		}
		if err != nil {
			return nil, err
		}
		class = windows.FileIdBothDirectoryInfo
		parsed, err := parseWindowsDirInfo(buffer)
		if err != nil {
			return nil, err
		}
		entries = append(entries, parsed...)
	}
}

// parseWindowsDirInfo reads a FILE_ID_BOTH_DIR_INFO chain, checking every offset and length against the buffer.
func parseWindowsDirInfo(buffer []byte) ([]windowsDirEntry, error) {
	var entries []windowsDirEntry
	for offset := 0; ; {
		if offset < 0 || offset+dirInfoName > len(buffer) {
			return nil, errors.New("malformed directory listing")
		}
		record := buffer[offset:]
		next := int(binary.LittleEndian.Uint32(record[dirInfoNextOffset:]))
		nameLength := int(binary.LittleEndian.Uint32(record[dirInfoNameLength:]))
		if nameLength%2 != 0 || dirInfoName+nameLength > len(record) {
			return nil, errors.New("malformed directory listing")
		}
		name := make([]uint16, nameLength/2)
		for i := range name {
			name[i] = binary.LittleEndian.Uint16(record[dirInfoName+2*i:])
		}
		text := string(utf16.Decode(name))
		if text != "." && text != ".." && text != "" {
			entries = append(entries, windowsDirEntry{name: text, attributes: binary.LittleEndian.Uint32(record[dirInfoAttributes:])})
		}
		if next == 0 {
			return entries, nil
		}
		if next < dirInfoName {
			return nil, errors.New("malformed directory listing")
		}
		offset += next
	}
}

// openWindowsChild opens name inside the open directory parent, never following a reparse point.
func openWindowsChild(parent windows.Handle, name string, access uint32) (windows.Handle, error) {
	if name == "" || strings.ContainsAny(name, `\/`+"\x00") {
		return 0, errors.New("invalid directory entry name")
	}
	object, err := windows.NewNTUnicodeString(name)
	if err != nil {
		return 0, err
	}
	attributes := windows.OBJECT_ATTRIBUTES{RootDirectory: parent, ObjectName: object}
	attributes.Length = uint32(unsafe.Sizeof(attributes))
	var handle windows.Handle
	var status windows.IO_STATUS_BLOCK
	err = windows.NtCreateFile(&handle, access, &attributes, &status, nil, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.FILE_OPEN, windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT, 0, 0)
	if err != nil {
		return 0, err
	}
	return handle, nil
}

func changeWindowsTree(directory windows.Handle, sid string, depth int) error {
	if depth > maxWindowsUserTreeDepth {
		return errors.New("the user directory is nested too deeply")
	}
	entries, err := listWindowsDirectory(directory)
	if err != nil {
		return err
	}
	var result error
	fileDACL := strings.ReplaceAll(windowsUserDACL(sid), "OICI", "")
	for _, entry := range entries {
		if entry.attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
			continue // a link or junction: never followed and never changed (its target may be anywhere)
		}
		handle, err := openWindowsChild(directory, entry.name, windowsTreeAccess)
		if err != nil {
			result = errors.Join(result, err)
			continue
		}
		result = errors.Join(result, changeWindowsTreeEntry(handle, sid, fileDACL, depth))
		windows.CloseHandle(handle)
	}
	return result
}

// changeWindowsTreeEntry re-checks the opened object itself (the listing may be stale) before changing it.
func changeWindowsTreeEntry(handle windows.Handle, sid, fileDACL string, depth int) error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return err
	}
	switch {
	case info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0:
		return nil
	case info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0:
		if err := setWindowsHandleDACL(handle, windowsUserDACL(sid)); err != nil {
			return err
		}
		return changeWindowsTree(handle, sid, depth+1)
	case info.NumberOfLinks > 1:
		return nil
	default:
		return setWindowsHandleDACL(handle, fileDACL)
	}
}
