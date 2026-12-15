//go:build windows

package machineguard

import (
	"context"
	"encoding/pem"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"unsafe"

	"github.com/pinksaucepasta/paperboat/cli/internal/machineguard/wfp"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
	"golang.org/x/sys/windows"
)

// Purge removes what the machine guard leaves after paperboatd (which runs it in-process as SYSTEM, RunInProcess)
// stopped: owned LocalMachine trust, the local access domain selection, the persistent WFP protection and its
// state. `pb uninstall` calls it once the service stopped the guard (OpUninstall) or is down, before removing the
// install. The guard has no task, service or payload of its own. Every step runs; failures are joined.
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
			return err
		}
		locks = append(locks, lifecycle)
		// A guard still serving (the service up) keeps its WFP filters and trust: removing them under it fails open.
		running, err := lockStoppedGuard(ctx, DefaultStateDir)
		if err != nil {
			return err
		}
		locks = append(locks, running)
		result = errors.Join(result, cleanupFailure(CleanupUninstall, cleanupGuardState(ctx)))
	} else if !os.IsNotExist(err) {
		result = errors.Join(result, cleanupFailure(CleanupStateInspect, err))
	}
	result = errors.Join(result, cleanupFailure(CleanupUninstall, removeResolverConfig(ctx, DefaultStateDir)))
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

// isPaperboatLocalRoot matches only the guard's own constrained root identity (as installLocalTrust and the macOS
// orphan sweep require), so a foreign root that merely shares the common name survives the sweep.
func isPaperboatLocalRoot(der []byte) bool {
	_, err := parseLocalTrustRoot(pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}))
	return err == nil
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
