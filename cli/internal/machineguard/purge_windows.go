//go:build windows

package machineguard

import (
	"context"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard/wfp"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

// windowsLocalRootSubject is the common name of every local browser root the
// guard installs. It is used only when the retained certificate state is gone.
const windowsLocalRootSubject = "Paperboat Local Root CA"

// Purge removes what the machine guard leaves after paperboatd (which runs it in-process as SYSTEM, RunInProcess)
// stopped: owned LocalMachine trust, the local access domain selection, the persistent WFP protection and its
// state. `pb uninstall` calls it once the Paperboat service is down. The guard has no task, service or payload of
// its own. Every step runs; failures are joined.
func Purge(ctx context.Context) error {
	if !elevation.IsCurrentProcessElevated() {
		return cleanupFailure(CleanupPrecondition, errors.New("removing the machine guard requires an elevated administrator"))
	}
	var result error
	stateExists := false
	var locks []io.Closer
	release := func() { // Windows cannot remove the state directory while its lock files are open
		for i := len(locks) - 1; i >= 0; i-- {
			_ = locks[i].Close()
		}
		locks = nil
	}
	defer release()
	if _, err := os.Stat(DefaultStateDir); err == nil {
		stateExists = true
		lifecycle, err := lockGuardLifecycle(DefaultStateDir)
		if err != nil {
			return cleanupFailure(CleanupUninstall, err)
		}
		locks = append(locks, lifecycle)
		// A guard still serving (the service up) keeps its WFP filters and trust: removing them under it fails open.
		running, err := lockStoppedGuard(ctx, DefaultStateDir)
		if err != nil {
			return cleanupFailure(CleanupUninstall, err)
		}
		locks = append(locks, running)
		result = errors.Join(result, cleanupFailure(CleanupUninstall, cleanupGuardState(ctx)))
	} else if !os.IsNotExist(err) {
		result = errors.Join(result, cleanupFailure(CleanupStateInspect, err))
	}
	result = errors.Join(result, cleanupFailure(CleanupWFPRemove, wfp.Remove(ctx)))
	result = errors.Join(result, cleanupFailure(CleanupCertificatesCleanup, removeGuardRoots(ctx, stateExists)))
	release()
	// The state holds the root records the steps above read: removed only after they all succeeded.
	if result == nil {
		result = errors.Join(result, cleanupFailure(CleanupStateRemove, removeOwnedPath(DefaultStateDir)))
	} else {
		result = errors.Join(result, fmt.Errorf("machine guard state %s retained; fix the errors above and retry", DefaultStateDir))
	}
	result = errors.Join(result, cleanupFailure(CleanupStateParentRemove, removeEmptyDirectory(filepath.Dir(DefaultStateDir))))
	return result
}

// cleanupGuardState removes the owned trust and the domain selection the stopped guard recorded (Purge holds
// the guard's locks).
func cleanupGuardState(ctx context.Context) error {
	roots, err := uninstallRoots(DefaultStateDir)
	if err != nil {
		return err
	}
	return errors.Join(cleanupWindowsOwnedTrust(ctx, roots), removeBrowserDomainSelection(DefaultStateDir))
}

// removeGuardRoots removes the owned roots recorded in state, then sweeps the
// LocalMachine ROOT store for any Paperboat local root whose state was lost.
func removeGuardRoots(ctx context.Context, stateExists bool) error {
	var result error
	if stateExists {
		roots, err := uninstallRoots(DefaultStateDir)
		if err != nil {
			result = err
		} else {
			result = cleanupWindowsOwnedTrust(ctx, roots)
		}
	}
	return errors.Join(result, removeLocalRootsBySubject(ctx))
}

func removeLocalRootsBySubject(ctx context.Context) error {
	name, _ := windows.UTF16PtrFromString("ROOT")
	store, err := windows.CertOpenStore(windows.CERT_STORE_PROV_SYSTEM_W, 0, 0, windows.CERT_SYSTEM_STORE_LOCAL_MACHINE|windows.CERT_STORE_OPEN_EXISTING_FLAG, uintptr(unsafe.Pointer(name)))
	if err != nil {
		return err
	}
	defer windows.CertCloseStore(store, 0)
	var previous *windows.CertContext
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		cert, e := windows.CertEnumCertificatesInStore(store, previous)
		if e != nil {
			if errors.Is(e, windows.Errno(windows.CRYPT_E_NOT_FOUND)) {
				return nil
			}
			return e
		}
		if cert == nil {
			return nil
		}
		previous = cert
		if isPaperboatLocalRoot(unsafe.Slice(cert.EncodedCert, cert.Length)) {
			if e = windows.CertDeleteCertificateFromStore(cert); e != nil {
				return e
			}
			previous = nil
		}
	}
}

func isPaperboatLocalRoot(der []byte) bool {
	certificate, err := x509.ParseCertificate(der)
	return err == nil && strings.Contains(certificate.Subject.CommonName, windowsLocalRootSubject)
}

// removeEmptyDirectory removes path only when nothing else remains in it.
func removeEmptyDirectory(path string) error {
	entries, err := os.ReadDir(path)
	if os.IsNotExist(err) {
		return nil
	}
	if err != nil {
		return err
	}
	if len(entries) != 0 {
		return nil
	}
	return os.Remove(path)
}

// removeOwnedPath removes a guard directory. Its state is readable by LocalSystem only, so an administrator needs
// the backup and restore privileges to list and delete it; an elevated console holds them disabled (an SSH session
// has them enabled, which hid the failure: "openfdat ...\MachineGuard\diagnostics: Access is denied").
func removeOwnedPath(path string) error {
	err := windowssecurity.WithBackupRestorePrivileges(func() error { return os.RemoveAll(path) })
	if err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}
