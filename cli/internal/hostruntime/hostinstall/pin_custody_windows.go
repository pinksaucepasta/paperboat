//go:build windows

package hostinstall

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"os"
	"path/filepath"
	"strings"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/service"
	"golang.org/x/sys/windows"
)

func pinWindowsArtifactAncestors(path string) (func() error, error) {
	var handles []windows.Handle
	closeAll := func() error {
		var err error
		for index := len(handles) - 1; index >= 0; index-- {
			err = errors.Join(err, windows.CloseHandle(handles[index]))
		}
		return err
	}
	for current := filepath.Clean(path); ; current = filepath.Dir(current) {
		p, err := windows.UTF16PtrFromString(current)
		if err != nil {
			closeAll()
			return nil, err
		}
		h, err := windows.CreateFile(p, windows.GENERIC_READ|windows.READ_CONTROL, windows.FILE_SHARE_READ|windows.FILE_SHARE_WRITE, nil, windows.OPEN_EXISTING, windows.FILE_FLAG_OPEN_REPARSE_POINT|windows.FILE_FLAG_BACKUP_SEMANTICS, 0)
		if err != nil {
			closeAll()
			return nil, err
		}
		handles = append(handles, h)
		var info windows.ByHandleFileInformation
		if err := windows.GetFileInformationByHandle(h, &info); err != nil {
			closeAll()
			return nil, err
		}
		if info.FileAttributes&windows.FILE_ATTRIBUTE_REPARSE_POINT != 0 || info.FileAttributes&windows.FILE_ATTRIBUTE_DIRECTORY == 0 {
			closeAll()
			return nil, ErrInvalidRequest
		}
		if filepath.Dir(current) == current {
			break
		}
	}
	return closeAll, nil
}

// prepareWindowsAccountPinRoot secures the install root the release slots live under. With one system install that
// root is the shared product directory the machine guard secures for every account, so it carries no account: the
// installed account is bound by the machine state root and the slots below. A first install has no runtime record
// yet; a record naming another account refuses.
func prepareWindowsAccountPinRoot(ctx context.Context, layout service.Layout, ownerSID string) error {
	canonical, err := service.DefaultLayout("windows")
	if err != nil || !strings.EqualFold(canonical.InstallRoot, layout.InstallRoot) || !validSID(ownerSID) {
		return ErrInvalidRequest
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := refuseWindowsRootForAnotherOwner(ownerSID); err != nil {
		return err
	}
	owner, err := windowsRuntimeTrustedOwner()
	if err != nil {
		return err
	}
	// Already-correct custody needs no exclusive writer.
	if windowsRuntimeSecurityMatches(layout.InstallRoot, owner, sharedProgramRootDACL) {
		return nil
	}
	return secureSharedProgramRoot(layout.InstallRoot)
}

func protectVerifiedWindowsReleasePin(ctx context.Context, path string, source installsource.Source, ownerSID string) (resultErr error) {
	if source.Distribution != installsource.Official {
		return ErrInvalidRequest
	}
	if err := source.Verify(path); err != nil {
		return err
	}
	// PE and platform policy checks open the image; afterwards exclusive handles
	// freeze its identity and the complete hash is checked again before repair.
	if err := verifyWindowsInstalledBinary(ctx, path, source.Architecture); err != nil {
		return err
	}
	release, err := pinWindowsArtifactAncestors(filepath.Dir(path))
	if err != nil {
		return err
	}
	defer func() { resultErr = errors.Join(resultErr, release()) }()
	handle, info, err := openWindowsRuntimeObject(path, false)
	if err != nil {
		return err
	}
	file := os.NewFile(uintptr(handle), path)
	defer func() { resultErr = errors.Join(resultErr, file.Close()) }()
	if info.NumberOfLinks != 1 {
		return ErrInvalidRequest
	}
	owner, err := windowsRuntimeTrustedOwner()
	if err != nil {
		return err
	}
	if err := checkWindowsRuntimeHandleSecurity(handle, owner, "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;BU)"); err != nil {
		return err
	}
	digest := sha256.New()
	length, err := io.Copy(digest, io.LimitReader(file, source.Length+1))
	if err != nil || length != source.Length || hex.EncodeToString(digest.Sum(nil)) != source.SHA256 {
		return errors.Join(ErrInvalidRequest, err)
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	if err := applyWindowsHandleOwnedDACL(handle, owner, "D:P(A;;FA;;;SY)(A;;FA;;;BA)(A;;0x1200a9;;;"+ownerSID+")"); err != nil {
		return err
	}
	return nil
}
