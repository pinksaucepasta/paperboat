//go:build windows

package diagnostics

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"golang.org/x/sys/windows"
)

// diagnosticOwner is the native Windows SID enforced for diagnostic files; elevated is SYSTEM or an elevated
// administrator, which share root\diagnostics.
type diagnosticOwner struct {
	sid      string
	elevated bool
}

func resolveDiagnosticOwner(config DiskConfig) (diagnosticOwner, error) {
	user, err := windows.GetCurrentThreadEffectiveToken().GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil || !user.User.Sid.IsValid() {
		return diagnosticOwner{}, invalidDiagnostic(err)
	}
	sid := user.User.Sid.String()
	elevated := windows.GetCurrentThreadEffectiveToken().IsElevated()
	if config.OwnerSID != "" {
		supplied, parseErr := windows.StringToSid(config.OwnerSID)
		if parseErr != nil || !supplied.Equals(user.User.Sid) {
			return diagnosticOwner{}, ErrInvalid
		}
		sid = supplied.String()
	}
	return diagnosticOwner{sid: sid, elevated: elevated}, nil
}

func diagnosticSDDL(owner diagnosticOwner) string {
	if owner.elevated || owner.sid == "S-1-5-18" {
		// One access list for root\diagnostics: paperboatd's SYSTEM-only one used to lock every elevated pb out of it.
		return "D:P(A;;FA;;;SY)(A;;FA;;;BA)"
	}
	return "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;FA;;;" + owner.sid + ")"
}

func ensureDiagnosticDirectory(path string, owner diagnosticOwner) error {
	if err := rejectReparseAncestors(path); err != nil {
		return fmt.Errorf("%w: validate diagnostic path before create", err)
	}
	if err := os.MkdirAll(path, 0o700); err != nil {
		return err
	}
	if err := rejectReparseAncestors(path); err != nil {
		return fmt.Errorf("%w: validate diagnostic path after create", err)
	}
	if err := applyDiagnosticACL(path, owner); err != nil {
		return fmt.Errorf("%w: apply diagnostic ACL", err)
	}
	if err := verifyDiagnosticDirectory(path, owner); err != nil {
		return fmt.Errorf("%w: verify diagnostic ACL", err)
	}
	return nil
}

func verifiedDiagnosticFile(path string, owner diagnosticOwner) (os.FileInfo, error) {
	if err := rejectReparseAncestors(filepath.Dir(path)); err != nil {
		return nil, err
	}
	info, err := os.Lstat(path)
	if err != nil || !validDiagnosticFile(path, info, owner) {
		return nil, invalidDiagnostic(err)
	}
	return info, nil
}

func validDiagnosticFile(path string, info os.FileInfo, owner diagnosticOwner) bool {
	return info != nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 && !isReparsePoint(path) && verifyDiagnosticACL(path, owner) == nil
}

func createDiagnosticSegment(path string, owner diagnosticOwner) error {
	if err := rejectReparseAncestors(filepath.Dir(path)); err != nil {
		return err
	}
	descriptor, err := windows.SecurityDescriptorFromString(diagnosticSDDL(owner))
	if err != nil {
		return err
	}
	attributes := windows.SecurityAttributes{Length: uint32(unsafe.Sizeof(windows.SecurityAttributes{})), SecurityDescriptor: descriptor}
	pointer, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	// Rotation must never replace an existing segment, including another
	// process's segment created with the same clock tick.
	handle, err := windows.CreateFile(pointer, windows.GENERIC_READ|windows.GENERIC_WRITE, windows.FILE_SHARE_READ, &attributes, windows.CREATE_NEW, windows.FILE_FLAG_OPEN_REPARSE_POINT, 0)
	runtime.KeepAlive(descriptor)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(handle), path)
	info, statErr := file.Stat()
	if statErr != nil || !validDiagnosticFile(path, info, owner) {
		return errors.Join(ErrInvalid, statErr, file.Close())
	}
	return file.Close()
}

// createDiagnosticNote returns a new file with the ring's protected ACL, without syncing it.
func createDiagnosticNote(path string, owner diagnosticOwner) (*os.File, error) {
	if err := createDiagnosticSegment(path, owner); err != nil {
		return nil, err
	}
	return openDiagnosticAppend(path, owner)
}

func openDiagnosticAppend(path string, owner diagnosticOwner) (*os.File, error) {
	before, err := verifiedDiagnosticFile(path, owner)
	if err != nil {
		return nil, err
	}
	file, err := os.OpenFile(path, os.O_WRONLY|os.O_APPEND, 0)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !validDiagnosticFile(path, info, owner) || !os.SameFile(before, info) {
		_ = file.Close()
		return nil, invalidDiagnostic(err)
	}
	return file, nil
}

func openDiagnosticRead(path string, owner diagnosticOwner) (*os.File, error) {
	before, err := verifiedDiagnosticFile(path, owner)
	if err != nil {
		return nil, err
	}
	file, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	info, err := file.Stat()
	if err != nil || !validDiagnosticFile(path, info, owner) || !os.SameFile(before, info) {
		_ = file.Close()
		return nil, invalidDiagnostic(err)
	}
	return file, nil
}

func removeDiagnosticFile(path string, owner diagnosticOwner) error {
	if _, err := verifiedDiagnosticFile(path, owner); err != nil {
		return err
	}
	return os.Remove(path)
}

// replaceDiagnosticNote retries while a reader of the old note, or another pb process replacing it, holds the
// destination, which Windows reports as access denied or a sharing violation. The bound is short: pb is exiting.
func replaceDiagnosticNote(from, to string) error {
	deadline := time.Now().Add(noteReplaceBudget)
	for {
		//paperboat:allow-source-policy atomic-replacement owner=diagnostics reason=same-directory-note-swap-with-busy-retry
		err := os.Rename(from, to)
		busy := errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION)
		if err == nil || !busy || time.Now().After(deadline) {
			return err
		}
		//paperboat:allow-source-policy sleep owner=diagnostics reason=bounded-file-replacement-retry
		time.Sleep(10 * time.Millisecond)
	}
}

const noteReplaceBudget = 500 * time.Millisecond

// segmentInUse reports a delete refused because another process has the file open without FILE_SHARE_DELETE.
func segmentInUse(err error) bool { return errors.Is(err, windows.ERROR_SHARING_VIOLATION) }

func writeDiagnosticAtomic(path string, value []byte, owner diagnosticOwner) error {
	if err := ensureDiagnosticDirectory(filepath.Dir(path), owner); err != nil {
		return err
	}
	if err := atomicfile.Write(path, value, atomicfile.Options{Mode: 0o600, OwnerUID: -1, OwnerGID: -1, SecurityDescriptor: diagnosticSDDL(owner)}); err != nil {
		return err
	}
	_, err := verifiedDiagnosticFile(path, owner)
	return err
}

func syncDirectory(_ string) error { return nil }

func rejectReparseAncestors(path string) error {
	path = filepath.Clean(path)
	volume := filepath.VolumeName(path)
	if volume == "" || !filepath.IsAbs(path) {
		return fmt.Errorf("%w: invalid Windows path", ErrInvalid)
	}
	current := volume + string(filepath.Separator)
	relative, err := filepath.Rel(current, path)
	if err != nil || relative == ".." || strings.HasPrefix(relative, ".."+string(filepath.Separator)) {
		return fmt.Errorf("%w: path is outside volume", ErrInvalid)
	}
	for _, part := range strings.Split(relative, string(filepath.Separator)) {
		if part == "" || part == "." {
			continue
		}
		current = filepath.Join(current, part)
		info, statErr := os.Lstat(current)
		if errors.Is(statErr, os.ErrNotExist) {
			break
		}
		if statErr != nil || info.Mode()&os.ModeSymlink != 0 || isReparsePoint(current) {
			return invalidDiagnostic(statErr)
		}
	}
	return nil
}

func isReparsePoint(path string) bool {
	attributes, err := windows.GetFileAttributes(windows.StringToUTF16Ptr(path))
	return err != nil || attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0
}

func verifyDiagnosticDirectory(path string, owner diagnosticOwner) error {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 || isReparsePoint(path) {
		return invalidDiagnostic(err)
	}
	return verifyDiagnosticACL(path, owner)
}

func applyDiagnosticACL(path string, owner diagnosticOwner) error {
	descriptor, err := windows.SecurityDescriptorFromString(diagnosticSDDL(owner))
	if err != nil {
		return err
	}
	abs, err := descriptor.ToAbsolute()
	if err != nil {
		return err
	}
	dacl, _, err := abs.DACL()
	if err != nil {
		return err
	}
	return windows.SetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil)
}

func verifyDiagnosticACL(path string, owner diagnosticOwner) error {
	descriptor, err := windows.GetNamedSecurityInfo(path, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION)
	if err != nil || descriptor == nil || !descriptor.IsValid() {
		return invalidDiagnostic(err)
	}
	control, _, err := descriptor.Control()
	if err != nil || control&windows.SE_DACL_PROTECTED == 0 {
		return invalidDiagnostic(err)
	}
	want, err := windows.SecurityDescriptorFromString(diagnosticSDDL(owner))
	if err != nil || daclPart(descriptor.String()) != daclPart(want.String()) {
		return invalidDiagnostic(err)
	}
	return nil
}

func daclPart(value string) string {
	index := strings.Index(value, "D:")
	if index < 0 {
		return ""
	}
	// Windows may add the AI control bit when it materializes an inherited
	// descriptor. The protected-DACL bit is checked separately above; compare
	// the complete ACE sequence so no additional principal can be admitted.
	open := strings.IndexByte(value[index:], '(')
	if open < 0 {
		return ""
	}
	return "D:" + value[index+open:]
}
