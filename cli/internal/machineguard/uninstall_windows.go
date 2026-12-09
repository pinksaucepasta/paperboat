//go:build windows

package machineguard

import (
	"bytes"
	"context"
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

func cleanupHistoricalTrust(ctx context.Context, cfg Config) error {
	roots, err := uninstallRoots(cfg.StateDir)
	if err != nil {
		return err
	}
	if err := cleanupWindowsOwnedTrust(ctx, roots); err != nil {
		return err
	}
	return removeBrowserDomainSelection(cfg.StateDir)
}

func cleanupWindowsOwnedTrust(ctx context.Context, roots []ownedRoot) error {
	for _, root := range roots {
		if err := ctx.Err(); err != nil {
			return err
		}
		if err := removeWindowsRoot(root); err != nil {
			return err
		}
		if err := withdrawWindowsCRL(root.certificate); err != nil {
			return err
		}
	}
	return removeOwnedRootState(roots)
}

func removeWindowsRoot(root ownedRoot) error {
	name, _ := windows.UTF16PtrFromString("ROOT")
	store, err := windows.CertOpenStore(windows.CERT_STORE_PROV_SYSTEM_W, 0, 0, windows.CERT_SYSTEM_STORE_LOCAL_MACHINE|windows.CERT_STORE_OPEN_EXISTING_FLAG, uintptr(unsafe.Pointer(name)))
	if err != nil {
		return err
	}
	defer windows.CertCloseStore(store, 0)
	var previous *windows.CertContext
	for {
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
		if bytes.Equal(unsafe.Slice(cert.EncodedCert, cert.Length), root.certificate.Raw) {
			// Deletion consumes only this exact matching certificate context.
			if e = windows.CertDeleteCertificateFromStore(cert); e != nil {
				return e
			}
			previous = nil
		}
	}
}
