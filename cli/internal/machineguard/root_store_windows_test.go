//go:build windows

package machineguard

import (
	"bytes"
	"errors"
	"unsafe"

	"golang.org/x/sys/windows"
)

func addWindowsRootFixture(root ownedRoot) error {
	name, _ := windows.UTF16PtrFromString("ROOT")
	store, err := windows.CertOpenStore(windows.CERT_STORE_PROV_SYSTEM_W, 0, 0, windows.CERT_SYSTEM_STORE_LOCAL_MACHINE|windows.CERT_STORE_OPEN_EXISTING_FLAG, uintptr(unsafe.Pointer(name)))
	if err != nil {
		return err
	}
	defer windows.CertCloseStore(store, 0)
	encoded := root.certificate.Raw
	certificate, err := windows.CertCreateCertificateContext(windows.X509_ASN_ENCODING|windows.PKCS_7_ASN_ENCODING, &encoded[0], uint32(len(encoded)))
	if err != nil {
		return err
	}
	defer windows.CertFreeCertificateContext(certificate)
	var added *windows.CertContext
	if err = windows.CertAddCertificateContextToStore(store, certificate, windows.CERT_STORE_ADD_REPLACE_EXISTING, &added); err != nil {
		return err
	}
	if added != nil {
		return windows.CertFreeCertificateContext(added)
	}
	return nil
}

func windowsUninstallRootPresent(raw []byte) (bool, error) {
	name, _ := windows.UTF16PtrFromString("ROOT")
	store, err := windows.CertOpenStore(windows.CERT_STORE_PROV_SYSTEM_W, 0, 0, windows.CERT_SYSTEM_STORE_LOCAL_MACHINE|windows.CERT_STORE_OPEN_EXISTING_FLAG, uintptr(unsafe.Pointer(name)))
	if err != nil {
		return false, err
	}
	defer windows.CertCloseStore(store, 0)
	var previous *windows.CertContext
	for {
		cert, e := windows.CertEnumCertificatesInStore(store, previous)
		if e != nil {
			if errors.Is(e, windows.Errno(windows.CRYPT_E_NOT_FOUND)) {
				return false, nil
			}
			return false, e
		}
		if cert == nil {
			return false, nil
		}
		previous = cert
		if bytes.Equal(unsafe.Slice(cert.EncodedCert, cert.Length), raw) {
			windows.CertFreeCertificateContext(cert)
			return true, nil
		}
	}
}
