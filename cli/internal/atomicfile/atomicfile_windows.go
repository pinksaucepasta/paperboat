//go:build windows

package atomicfile

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"time"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

type Stage string

const (
	StageValidate Stage = "validate"
	StageCreate   Stage = "create"
	StageWrite    Stage = "write"
	StageOwner    Stage = "owner"
	StageReplace  Stage = "replace"
)

type Error struct {
	Stage Stage
	Path  string
	Err   error
}

func (e *Error) Error() string { return "atomic file write failed" }
func (e *Error) Unwrap() error {
	if e == nil {
		return nil
	}
	return e.Err
}

type Options struct {
	Mode     fs.FileMode
	OwnerUID int
	OwnerGID int
	// SecurityDescriptor is an optional SDDL descriptor. If empty, Write uses
	// a protected descriptor for the current owner, SYSTEM, and Administrators.
	// Windows does not have meaningful POSIX UID/GID ownership, so callers must
	// leave OwnerUID and OwnerGID as -1 and use a security descriptor instead.
	SecurityDescriptor string
	// Volatile skips the disk flushes for a file its writer makes again after a power cut; see the Unix Options.
	Volatile bool
}

// Write creates a same-directory temporary file with its final protected
// security descriptor in CreateFileW, writes and flushes its contents, then
// replaces the destination with MOVEFILE_WRITE_THROUGH. It deliberately
// rejects POSIX ownership requests: treating a Windows token as a UID would
// be fake security.
func Write(path string, data []byte, options Options) (resultErr error) {
	path = filepath.Clean(path)
	if !filepath.IsAbs(path) || options.Mode.Perm() == 0 || options.Mode&^fs.ModePerm != 0 || options.OwnerUID != -1 || options.OwnerGID != -1 {
		return &Error{Stage: StageValidate, Path: path, Err: errors.New("invalid Windows path, mode, or POSIX owner")}
	}
	parent := filepath.Dir(path)
	if err := secureDirectory(parent); err != nil {
		return &Error{Stage: StageValidate, Path: path, Err: err}
	}
	if err := regularNonReparse(path, true); err != nil {
		return &Error{Stage: StageValidate, Path: path, Err: err}
	}
	descriptor := options.SecurityDescriptor
	if descriptor == "" {
		resolved, err := currentOwnerSecurityDescriptor()
		if err != nil {
			return &Error{Stage: StageOwner, Path: path, Err: err}
		}
		descriptor = resolved
	}
	if _, err := windows.SecurityDescriptorFromString(descriptor); err != nil {
		return &Error{Stage: StageValidate, Path: path, Err: err}
	}
	//paperboat:allow-source-policy atomic-replacement owner=atomicfile-windows reason=same-directory-protected-staging
	temporary, temporaryPath, err := createProtectedTemporary(parent, descriptor)
	if err != nil {
		return &Error{Stage: StageCreate, Path: path, Err: err}
	}
	published := false
	defer func() {
		var closeErr, removeErr error
		if temporary != nil {
			closeErr = temporary.Close()
		}
		if !published {
			removeErr = os.Remove(temporaryPath)
		}
		if err := errors.Join(closeErr, removeErr); err != nil {
			resultErr = errors.Join(resultErr, &Error{Stage: StageWrite, Path: path, Err: err})
		}
	}()
	if _, err := temporary.Write(data); err != nil {
		return &Error{Stage: StageWrite, Path: path, Err: err}
	}
	if !options.Volatile {
		if err := temporary.Sync(); err != nil {
			return &Error{Stage: StageWrite, Path: path, Err: err}
		}
	}
	closeErr := temporary.Close()
	temporary = nil
	if err := closeErr; err != nil {
		return &Error{Stage: StageWrite, Path: path, Err: err}
	}
	from, err := windows.UTF16PtrFromString(temporaryPath)
	if err != nil {
		return &Error{Stage: StageReplace, Path: path, Err: err}
	}
	to, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return &Error{Stage: StageReplace, Path: path, Err: err}
	}
	replace := func() error {
		return windows.MoveFileEx(from, to, windows.MOVEFILE_REPLACE_EXISTING|windows.MOVEFILE_WRITE_THROUGH)
	}
	if options.Volatile {
		// MoveFileEx refuses a destination that Flush holds open; Root.Rename replaces it (POSIX semantics).
		directory, err := os.OpenRoot(parent)
		if err != nil {
			return &Error{Stage: StageReplace, Path: path, Err: err}
		}
		defer directory.Close()
		replace = func() error { return directory.Rename(filepath.Base(temporaryPath), filepath.Base(path)) }
	}
	if err := replaceRetrying(replace); err != nil {
		return &Error{Stage: StageReplace, Path: path, Err: err}
	}
	published = true
	return nil
}

// Flush puts a file written with Volatile on the disk as it is now. A file that is gone needs none.
func Flush(path string) error {
	file, err := openForFlush(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return errors.Join(file.Sync(), file.Close())
}

// openForFlush lets Write replace the file while a slow disk still flushes it: os.OpenFile does not share deletion.
func openForFlush(path string) (*os.File, error) {
	name, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return nil, err
	}
	handle, err := windows.CreateFile(name, windows.GENERIC_WRITE, // FlushFileBuffers needs write access
		windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE|windows.FILE_SHARE_DELETE, nil, windows.OPEN_EXISTING, windows.FILE_ATTRIBUTE_NORMAL, 0)
	if err != nil {
		return nil, &os.PathError{Op: "open", Path: path, Err: err}
	}
	return os.NewFile(uintptr(handle), path), nil
}

// replaceRetrying survives a reader (a scanner, an indexer, another pb process) holding the destination for a moment:
// Windows reports that as access denied or a sharing violation. Same bound as the other Windows file replacements
// (updated/activation_windows.go retryWindowsFileOperation, machineguard/server_windows.go).
func replaceRetrying(replace func() error) error {
	deadline := time.Now().Add(replaceRetryBudget)
	for {
		err := replace()
		busy := errors.Is(err, windows.ERROR_ACCESS_DENIED) || errors.Is(err, windows.ERROR_SHARING_VIOLATION) || errors.Is(err, windows.ERROR_LOCK_VIOLATION)
		if err == nil || !busy || time.Now().After(deadline) {
			return err
		}
		//paperboat:allow-source-policy sleep owner=atomicfile reason=bounded-file-replacement-retry
		time.Sleep(100 * time.Millisecond)
	}
}

const replaceRetryBudget = 5 * time.Second

func createProtectedTemporary(parent, descriptor string) (*os.File, string, error) {
	finalDescriptor, err := windows.SecurityDescriptorFromString(descriptor)
	if err != nil {
		return nil, "", err
	}
	creationDescriptorText := descriptor
	finalOwner, _, ownerErr := finalDescriptor.Owner()
	systemOwner, systemOwnerErr := windows.CreateWellKnownSid(windows.WinLocalSystemSid)
	if err := errors.Join(ownerErr, systemOwnerErr); err != nil {
		return nil, "", err
	}
	transitionToSystem := finalOwner != nil && finalOwner.Equals(systemOwner)
	var administratorsOwner *windows.SID
	if transitionToSystem {
		if !strings.HasPrefix(descriptor, "O:SY") {
			return nil, "", windows.ERROR_INVALID_SECURITY_DESCR
		}
		creationDescriptorText = strings.TrimPrefix(descriptor, "O:SY")
		administratorsOwner, err = windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
		if err != nil {
			return nil, "", err
		}
	}
	creationDescriptor, err := windows.SecurityDescriptorFromString(creationDescriptorText)
	if err != nil {
		return nil, "", err
	}
	attributes := windows.SecurityAttributes{
		Length:             uint32(unsafe.Sizeof(windows.SecurityAttributes{})),
		SecurityDescriptor: creationDescriptor,
	}
	for attempt := 0; attempt < 16; attempt++ {
		random := make([]byte, 16)
		if _, err := rand.Read(random); err != nil {
			return nil, "", err
		}
		path := filepath.Join(parent, ".paperboat-"+hex.EncodeToString(random))
		pathUTF16, err := windows.UTF16PtrFromString(path)
		if err != nil {
			return nil, "", err
		}
		var handle windows.Handle
		create := func() error {
			var createErr error
			handle, createErr = windows.CreateFile(pathUTF16, windows.GENERIC_READ|windows.GENERIC_WRITE|windows.READ_CONTROL|windows.WRITE_DAC|windows.WRITE_OWNER, 0, &attributes, windows.CREATE_NEW, windows.FILE_ATTRIBUTE_NORMAL|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
			return createErr
		}
		if transitionToSystem {
			err = windowssecurity.WithRestorePrivilegeAndOwner(administratorsOwner, create)
		} else {
			err = create()
		}
		runtime.KeepAlive(creationDescriptor)
		if err == windows.ERROR_FILE_EXISTS || err == windows.ERROR_ALREADY_EXISTS {
			continue
		}
		if err != nil {
			if handle != 0 {
				closeErr := windows.CloseHandle(handle)
				removeErr := os.Remove(path)
				if errors.Is(removeErr, os.ErrNotExist) {
					removeErr = nil
				}
				err = errors.Join(err, closeErr, removeErr)
			}
			return nil, "", err
		}
		if transitionToSystem {
			ownerMatches, transitionErr := windowssecurity.CheckHandleOwnerMatchesSID(handle, administratorsOwner)
			if transitionErr == nil && !ownerMatches {
				transitionErr = windows.ERROR_INVALID_SECURITY_DESCR
			}
			if transitionErr == nil {
				daclMatches, probeErr := windowssecurity.CheckProtectedHandleDACLMatches(handle, creationDescriptorText)
				transitionErr = probeErr
				if probeErr == nil && !daclMatches {
					transitionErr = windows.ERROR_INVALID_SECURITY_DESCR
				}
			}
			absoluteDescriptor, absoluteErr := finalDescriptor.ToAbsolute()
			transitionErr = errors.Join(transitionErr, absoluteErr)
			var dacl *windows.ACL
			var daclErr error
			if transitionErr == nil {
				dacl, _, daclErr = absoluteDescriptor.DACL()
			}
			transitionErr = errors.Join(transitionErr, daclErr)
			if transitionErr == nil {
				transitionErr = windowssecurity.WithRestorePrivilege(func() error {
					if err := windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.DACL_SECURITY_INFORMATION|windows.PROTECTED_DACL_SECURITY_INFORMATION, nil, nil, dacl, nil); err != nil {
						return err
					}
					runtime.KeepAlive(absoluteDescriptor)
					matches, err := windowssecurity.CheckProtectedHandleDACLMatches(handle, descriptor)
					if err != nil {
						return err
					}
					if !matches {
						return windows.ERROR_INVALID_SECURITY_DESCR
					}
					return windows.SetSecurityInfo(handle, windows.SE_FILE_OBJECT, windows.OWNER_SECURITY_INFORMATION, systemOwner, nil, nil, nil)
				})
				runtime.KeepAlive(absoluteDescriptor)
			}
			if transitionErr == nil {
				matches, probeErr := windowssecurity.CheckHandleOwnerMatchesSID(handle, systemOwner)
				transitionErr = probeErr
				if probeErr == nil && !matches {
					transitionErr = windows.ERROR_INVALID_SECURITY_DESCR
				}
			}
			if transitionErr == nil {
				matches, probeErr := windowssecurity.CheckProtectedHandleDACLMatches(handle, descriptor)
				transitionErr = probeErr
				if probeErr == nil && !matches {
					transitionErr = windows.ERROR_INVALID_SECURITY_DESCR
				}
			}
			if transitionErr != nil {
				return nil, "", errors.Join(transitionErr, windows.CloseHandle(handle), os.Remove(path))
			}
		}
		file := os.NewFile(uintptr(handle), path)
		if file == nil {
			return nil, "", errors.Join(errors.New("wrap protected temporary file handle"), windows.CloseHandle(handle), os.Remove(path))
		}
		return file, path, nil
	}
	return nil, "", windows.ERROR_FILE_EXISTS
}

// DefaultSecurityDescriptor is the protected descriptor Write applies when Options.SecurityDescriptor
// is empty: full control for the current user, SYSTEM and Administrators, no inheritance.
func DefaultSecurityDescriptor() (string, error) { return currentOwnerSecurityDescriptor() }

func currentOwnerSecurityDescriptor() (descriptor string, resultErr error) {
	token, err := windowssecurity.OpenEffectiveToken()
	if err != nil {
		return "", err
	}
	defer func() {
		resultErr = errors.Join(resultErr, token.Close())
		if resultErr != nil {
			descriptor = ""
		}
	}()
	user, err := token.GetTokenUser()
	if err != nil || user == nil || user.User.Sid == nil || !user.User.Sid.IsValid() {
		if err == nil {
			err = errors.New("current Windows token has no valid owner SID")
		}
		return "", err
	}
	sid := user.User.Sid.String()
	descriptor = "D:P(A;;FA;;;SY)(A;;FA;;;BA)"
	if sid != "S-1-5-18" {
		descriptor += "(A;;FA;;;" + sid + ")"
	}
	return descriptor, nil
}

func secureDirectory(path string) error {
	info, err := os.Lstat(path)
	if err != nil || !info.IsDir() || info.Mode()&os.ModeSymlink != 0 {
		if err == nil {
			err = errors.New("parent is not a real directory")
		}
		return err
	}
	nativePath, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attributes, err := windows.GetFileAttributes(nativePath)
	if err != nil || attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		if err == nil {
			err = errors.New("parent is a reparse point")
		}
		return err
	}
	return nil
}

func regularNonReparse(path string, allowMissing bool) error {
	info, err := os.Lstat(path)
	if errors.Is(err, os.ErrNotExist) && allowMissing {
		return nil
	}
	if err != nil || !info.Mode().IsRegular() || info.Mode()&os.ModeSymlink != 0 {
		if err == nil {
			err = errors.New("destination is not a regular file")
		}
		return err
	}
	nativePath, err := windows.UTF16PtrFromString(path)
	if err != nil {
		return err
	}
	attributes, err := windows.GetFileAttributes(nativePath)
	if err != nil || attributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		if err == nil {
			err = errors.New("destination is a reparse point")
		}
		return err
	}
	return nil
}
