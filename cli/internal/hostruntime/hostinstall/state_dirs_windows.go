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

	"github.com/pinksaucepasta/paperboat/cli/internal/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

// The state directories' DACLs (protected: nothing inherited from ProgramData).
//
//	Base   SYSTEM + Administrators full, inherited (ssh\ and anything else made there); the login user may list and
//	       traverse Base itself only (to reach user\)
//	root\  SYSTEM + Administrators only (inherited by its contents)
//	run\   the same as root\ (Windows uses named pipes; the directory only exists for statedir.RunDir())
//	user\  SYSTEM + Administrators + the login user, full, inherited by what is created inside
func windowsBaseDACL(userSID string) string {
	return "D:P(A;OICI;FA;;;SY)(A;OICI;FA;;;BA)(A;;0x1200a9;;;" + userSID + ")"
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
// Inside user\ it only gives the login user back what another account created there (repairWindowsUserTree).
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
		if item.path == statedir.UserDir() {
			if err := parkForeignWindowsUserDir(install.SID); err != nil {
				return fmt.Errorf("preparing %s: %w", item.path, err)
			}
		}
		if err := ensureWindowsDirectoryDACL(item.path, item.dacl); err != nil {
			return fmt.Errorf("preparing %s: %w", item.path, err)
		}
	}
	if err := repairWindowsUserTree(install.SID); err != nil {
		return fmt.Errorf("giving the login user back its Paperboat state in %s: %w", statedir.UserDir(), err)
	}
	return nil
}

// repairWindowsUserTree gives the login user (sid) every entry under user\ that another account owns: SYSTEM or an
// elevated administrator writing there leaves entries the login user's host child and sessions owner cannot use
// (the catalog requires runtime\ to be the login user's). Such an entry gets owner sid and sid's protected full-control
// DACL. The walk is by handle, never following a reparse point; it leaves alone what the login user already owns, a
// file with a second hard link (its other name may be outside the tree) and shared credential lock directories
// (their exact DACL is checked by every account that waits on them). Backup and restore privileges let it open a
// SYSTEM-only entry and set an owner other than the caller; both paperboatd and the elevated installer hold them.
func repairWindowsUserTree(sid string) error {
	return windowssecurity.WithBackupRestorePrivileges(func() error {
		root, err := openWindowsDirectoryNoFollow(statedir.UserDir(), windowsRepairAccess|windows.FILE_LIST_DIRECTORY)
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			return nil
		}
		if err != nil {
			return err
		}
		defer windows.CloseHandle(root)
		return repairWindowsUserChildren(root, statedir.UserDir(), sid, 0)
	})
}

const windowsRepairAccess = windows.READ_CONTROL | windows.WRITE_DAC | windows.WRITE_OWNER | windows.FILE_READ_ATTRIBUTES | windows.SYNCHRONIZE

func repairWindowsUserChildren(directory windows.Handle, path, sid string, depth int) error {
	if depth > maxWindowsUserTreeDepth {
		return fmt.Errorf("%s is nested too deeply", path)
	}
	entries, err := listWindowsDirectory(directory)
	if err != nil {
		return fmt.Errorf("listing %s: %w", path, err)
	}
	var result error
	for _, entry := range entries {
		directoryEntry := entry.attributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0
		if entry.attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || (directoryEntry && strings.HasSuffix(entry.name, config.SharedLockDirectorySuffix)) {
			continue
		}
		access := uint32(windowsRepairAccess)
		if directoryEntry {
			access |= windows.FILE_LIST_DIRECTORY // READ_CONTROL and the rest never conflict with a file's share mode
		}
		childPath := filepath.Join(path, entry.name)
		child, err := openWindowsChild(directory, entry.name, access)
		if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
			continue // removed while the walk ran
		}
		if err != nil {
			result = errors.Join(result, fmt.Errorf("opening %s: %w", childPath, err))
			continue
		}
		result = errors.Join(result, repairWindowsUserEntry(child, childPath, sid, directoryEntry, depth))
		windows.CloseHandle(child)
	}
	return result
}

// repairWindowsUserEntry re-owns the opened entry if another account owns it, then walks it if it is a directory.
func repairWindowsUserEntry(handle windows.Handle, path, sid string, listed bool, depth int) error {
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return fmt.Errorf("reading %s: %w", path, err)
	}
	directory := info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY != 0
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || directory != listed || (!directory && info.NumberOfLinks > 1) {
		return nil // swapped since the listing, or a hard link: never changed through this name
	}
	descriptor, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return fmt.Errorf("reading the owner of %s: %w", path, err)
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		return fmt.Errorf("reading the owner of %s: %w", path, err)
	}
	if owner == nil || owner.String() != sid {
		dacl := "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + sid + ")"
		if directory {
			dacl = windowssecurity.OwnerFullControlDirectoryDACL(sid)
		}
		wanted, err := windows.SecurityDescriptorFromString("O:" + sid + dacl)
		if err != nil {
			return err
		}
		// SetKernelObjectSecurity: no propagation into children, which the walk visits and judges one by one.
		if err := windows.SetKernelObjectSecurity(handle, windows.OWNER_SECURITY_INFORMATION|windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, wanted); err != nil {
			return fmt.Errorf("giving %s to the login user: %w", path, err)
		}
	}
	if !directory {
		return nil
	}
	return repairWindowsUserChildren(handle, path, sid, depth+1)
}

// parkForeignWindowsUserDir parks a user\ that was not made for the account sid: an owner other than SYSTEM,
// Administrators or that account, or an access list that is not exactly that account's (a tree another login user
// left, or one planted before paperboatd started). Such a tree is never adopted; set-user parks first, so this is
// only a stale or planted tree. A reparse point at user\ is refused by the park and left in place.
func parkForeignWindowsUserDir(sid string) error {
	handle, err := windows.CreateFile(windows.StringToUTF16Ptr(statedir.UserDir()), windows.READ_CONTROL,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		return nil
	}
	if err != nil {
		return err
	}
	ours, err := windowsUserDirIsFor(handle, sid)
	windows.CloseHandle(handle)
	if err != nil || ours {
		return err
	}
	return ParkWindowsUserDir()
}

// windowsUserDirIsFor reports whether the opened user\ has a trusted owner (or sid) and exactly sid's access list.
func windowsUserDirIsFor(handle windows.Handle, sid string) (bool, error) {
	descriptor, err := windows.GetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION)
	if err != nil {
		return false, err
	}
	owner, _, err := descriptor.Owner()
	if err != nil {
		return false, err
	}
	if !statedir.TrustedWindowsOwner(owner) && (owner == nil || owner.String() != sid) {
		return false, nil
	}
	return windowssecurity.CheckProtectedHandleDACLMatches(handle, windowsUserDACL(sid))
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

// setWindowsHandleDACL sets the opened directory's own protected DACL. SetKernelObjectSecurity, unlike SetSecurityInfo,
// never propagates inheritable ACEs to existing children: user\ holds what the login user made there, and a hard link
// in it to a file outside would otherwise be given user\'s access list (which grants the login user full control).
func setWindowsHandleDACL(handle windows.Handle, sddl string) error {
	descriptor, err := windows.SecurityDescriptorFromString(sddl)
	if err != nil {
		return err
	}
	return windows.SetKernelObjectSecurity(handle, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, descriptor)
}

// ParkWindowsUserDir (set-user only; paperboatd stopped both children) moves the old login user's user\ to
// root\parked\user with one rename through a handle opened on user\ itself: a reparse point there is refused,
// nothing inside is opened or changed, and the new login user gets a fresh user\ (PrepareDirs, __userdir ensure).
// Only the latest parked tree is kept: the one before is deleted by handle, never through a reparse point
// (removeOwnedTree). Windows has no RunDir()\user to park: its sockets are named pipes, checked by server process.
// A handle the old account still holds keeps pointing into the parked tree, never into the new one; while one is
// open on a file inside, NTFS refuses the rename and set-user fails with the old account still recorded. Windows
// grants every account "bypass traverse checking", so the old account can still open its own parked files by their
// full path until the next set-user deletes them; the new account has no access to them (only the old account's
// ACEs).
func ParkWindowsUserDir() error {
	user := statedir.UserDir()
	handle, err := windows.CreateFile(windows.StringToUTF16Ptr(user), windows.DELETE|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("opening %s to move it aside: %w", user, err)
	}
	defer windows.CloseHandle(handle)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("%s is not a plain directory; it is left in place", user)
	}
	parking := filepath.Join(statedir.RootDir(), "parked")
	if err := removeOwnedTree(parking); err != nil {
		return fmt.Errorf("removing the previously parked tree in %s: %w", parking, err)
	}
	if err := ensureWindowsDirectoryDACL(parking, windowsRootDACL()); err != nil {
		return fmt.Errorf("preparing %s: %w", parking, err)
	}
	return renameWindowsHandle(handle, filepath.Join(parking, "user"))
}

// RestoreWindowsUserDir undoes ParkWindowsUserDir when set-user could not record the new account: root\parked\user goes
// back to user\ by the same handle rename (never replacing, a reparse point refused). Nothing parked is not an error.
func RestoreWindowsUserDir() error {
	parked := filepath.Join(statedir.RootDir(), "parked", "user")
	handle, err := windows.CreateFile(windows.StringToUTF16Ptr(parked), windows.DELETE|windows.FILE_READ_ATTRIBUTES|windows.SYNCHRONIZE,
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING,
		windows.FILE_FLAG_BACKUP_SEMANTICS|windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	if errors.Is(err, windows.ERROR_FILE_NOT_FOUND) || errors.Is(err, windows.ERROR_PATH_NOT_FOUND) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("opening %s to put it back: %w", parked, err)
	}
	defer windows.CloseHandle(handle)
	var info windows.ByHandleFileInformation
	if err := windows.GetFileInformationByHandle(handle, &info); err != nil {
		return err
	}
	if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
		return fmt.Errorf("%s is not a plain directory; it is left in place", parked)
	}
	return renameWindowsHandle(handle, statedir.UserDir())
}

// renameWindowsHandle renames the opened object to target (FileRenameInfo, never replacing an existing name).
func renameWindowsHandle(handle windows.Handle, target string) error {
	// FILE_RENAME_INFO (winbase.h): Flags/ReplaceIfExists, RootDirectory, FileNameLength, FileName[].
	type fileRenameInfo struct {
		Flags          uint32
		RootDirectory  windows.Handle
		FileNameLength uint32
		FileName       [1]uint16
	}
	name, err := windows.UTF16FromString(target)
	if err != nil {
		return err
	}
	buffer := make([]byte, unsafe.Offsetof(fileRenameInfo{}.FileName)+uintptr(len(name))*2)
	info := (*fileRenameInfo)(unsafe.Pointer(&buffer[0]))
	info.FileNameLength = uint32(len(name)-1) * 2
	copy(unsafe.Slice((*uint16)(unsafe.Pointer(&info.FileName[0])), len(name)), name)
	if err := windows.SetFileInformationByHandle(handle, windows.FileRenameInfo, &buffer[0], uint32(len(buffer))); err != nil {
		return fmt.Errorf("moving the old login user's Paperboat state to %s: %w", target, err)
	}
	return nil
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
	// Backup intent only takes effect while the caller enabled backup/restore privileges (repairWindowsUserTree).
	err = windows.NtCreateFile(&handle, access, &attributes, &status, nil, 0, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, windows.FILE_OPEN, windows.FILE_OPEN_REPARSE_POINT|windows.FILE_SYNCHRONOUS_IO_NONALERT|windows.FILE_OPEN_FOR_BACKUP_INTENT, 0, 0)
	if err != nil {
		return 0, err
	}
	return handle, nil
}
