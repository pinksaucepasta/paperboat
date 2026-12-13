//go:build windows

package machineguard

import (
	"bytes"
	"context"
	"encoding/pem"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func covR3win16AssertErrContains(t *testing.T, err error, want string) {
	t.Helper()
	if err == nil || !strings.Contains(err.Error(), want) {
		t.Fatalf("err = %v, want refusal containing %q", err, want)
	}
}

func covR3win16AssertDirEmpty(t *testing.T, dir string) {
	t.Helper()
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatalf("read state dir: %v", err)
	}
	if len(entries) != 0 {
		names := make([]string, 0, len(entries))
		for _, entry := range entries {
			names = append(names, entry.Name())
		}
		t.Fatalf("%s not empty: %v", dir, names)
	}
}

func covR3win16ForeignPEM(t *testing.T) []byte {
	t.Helper()
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: selfSignedRootDER(t, "Corporate Root")})
}

func covR3win16AddDERToMemoryStore(t *testing.T, store windows.Handle, der []byte) {
	t.Helper()
	if len(der) == 0 {
		t.Fatal("certificate DER is empty")
	}
	certificate, err := windows.CertCreateCertificateContext(windows.X509_ASN_ENCODING|windows.PKCS_7_ASN_ENCODING, &der[0], uint32(len(der)))
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CertFreeCertificateContext(certificate)
	var added *windows.CertContext
	if err = windows.CertAddCertificateContextToStore(store, certificate, windows.CERT_STORE_ADD_REPLACE_EXISTING, &added); err != nil {
		t.Fatal(err)
	}
	if added != nil {
		windows.CertFreeCertificateContext(added)
	}
}

func TestCovR3Win16InstallLocalTrustRefusesInvalidRoots(t *testing.T) {
	cases := []struct {
		name           string
		certificatePEM []byte
		want           string
	}{
		{name: "garbage PEM", certificatePEM: []byte("not a certificate"), want: "invalid Paperboat local CA certificate"},
		{name: "junk DER", certificatePEM: pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("junk")}), want: "parse Paperboat local CA certificate"},
		{name: "foreign root", certificatePEM: covR3win16ForeignPEM(t), want: "certificate is not the constrained Paperboat local CA"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			err := installLocalTrust(context.Background(), Config{}, tc.certificatePEM)
			covR3win16AssertErrContains(t, err, tc.want)
		})
	}
}

func TestCovR3Win16RemoveLocalTrustRefusesBeforeTouchingStore(t *testing.T) {
	t.Run("cancelled context wins over garbage PEM", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := removeLocalTrust(ctx, Config{}, []byte("not a certificate"))
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled before the PEM is parsed", err)
		}
	})

	t.Run("cancelled context with a valid root", func(t *testing.T) {
		_, _, rootPEM := renewalFixture(t, 365)
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := removeLocalTrust(ctx, Config{}, rootPEM)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
	})

	t.Run("garbage PEM", func(t *testing.T) {
		err := removeLocalTrust(context.Background(), Config{}, []byte("not a certificate"))
		covR3win16AssertErrContains(t, err, "invalid Paperboat local CA certificate")
	})

	t.Run("foreign root", func(t *testing.T) {
		err := removeLocalTrust(context.Background(), Config{}, covR3win16ForeignPEM(t))
		covR3win16AssertErrContains(t, err, "certificate is not the constrained Paperboat local CA")
	})
}

func TestCovR3Win16CleanupHistoricalTrustExceptWithoutRetiredRoots(t *testing.T) {
	t.Run("empty state and nil active root", func(t *testing.T) {
		state := t.TempDir()
		if err := cleanupHistoricalTrustExcept(context.Background(), Config{StateDir: state}, nil); err != nil {
			t.Fatalf("err = %v, want nil when there are no retired roots", err)
		}
		covR3win16AssertDirEmpty(t, state)
	})

	t.Run("garbage active root", func(t *testing.T) {
		state := t.TempDir()
		err := cleanupHistoricalTrustExcept(context.Background(), Config{StateDir: state}, []byte("not a certificate"))
		covR3win16AssertErrContains(t, err, "invalid Paperboat local CA certificate")
		covR3win16AssertDirEmpty(t, state)
	})

	t.Run("valid root absent from state", func(t *testing.T) {
		state := t.TempDir()
		_, _, activePEM := renewalFixture(t, 365)
		err := cleanupHistoricalTrustExcept(context.Background(), Config{StateDir: state}, activePEM)
		covR3win16AssertErrContains(t, err, "active Paperboat local CA is missing from protected state")
		covR3win16AssertDirEmpty(t, state)
	})
}

func TestCovR3Win16WindowsRootPresentInMemoryStore(t *testing.T) {
	store, err := windows.CertOpenStore(windows.CERT_STORE_PROV_MEMORY, 0, 0, 0, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer windows.CertCloseStore(store, 0)

	derA := selfSignedRootDER(t, "CovR3Win16 Root A")
	derB := selfSignedRootDER(t, "CovR3Win16 Root B")

	assertPresent := func(raw []byte, want bool, what string) {
		t.Helper()
		got, err := windowsRootPresent(store, raw)
		if err != nil {
			t.Fatalf("%s: %v", what, err)
		}
		if got != want {
			t.Fatalf("%s: present = %v, want %v", what, got, want)
		}
	}

	assertPresent(derA, false, "empty memory store")
	covR3win16AddDERToMemoryStore(t, store, derA)
	assertPresent(derA, true, "exact bytes after add")
	assertPresent(derB, false, "different root")
	assertPresent(derA[:len(derA)-1], false, "truncated root")
	assertPresent([]byte{}, false, "empty input")
}

func TestCovR3Win16OpenWindowsRootStoreErrors(t *testing.T) {
	t.Run("store name containing NUL", func(t *testing.T) {
		handle, err := openWindowsRootStore(windows.CERT_SYSTEM_STORE_LOCAL_MACHINE, "ROOT\x00bogus")
		if err == nil {
			if handle != 0 {
				windows.CertCloseStore(handle, 0)
			}
			t.Fatal("err = nil, want the UTF16PtrFromString refusal")
		}
		if handle != 0 {
			windows.CertCloseStore(handle, 0)
			t.Fatalf("handle = %v, want 0 on error", handle)
		}
	})

	t.Run("missing store", func(t *testing.T) {
		handle, err := openWindowsRootStore(windows.CERT_SYSTEM_STORE_LOCAL_MACHINE, "CovR3Win16MissingStore")
		if err == nil {
			if handle != 0 {
				windows.CertCloseStore(handle, 0)
			}
			t.Fatal("err = nil, want the CertOpenStore refusal for a missing store")
		}
		if handle != 0 {
			windows.CertCloseStore(handle, 0)
			t.Fatalf("handle = %v, want 0 on error", handle)
		}
	})

	t.Run("existing ROOT store opens", func(t *testing.T) {
		handle, err := openWindowsRootStore(windows.CERT_SYSTEM_STORE_LOCAL_MACHINE, "ROOT")
		if err != nil {
			t.Fatal(err)
		}
		if handle == 0 {
			t.Fatal("handle = 0, want a non-zero store handle")
		}
		windows.CertCloseStore(handle, 0)
	})
}

func TestCovR3Win16CleanupWindowsOwnedTrustCancelledKeepsState(t *testing.T) {
	t.Run("cancelled context keeps owned state", func(t *testing.T) {
		state := t.TempDir()
		owned := createOwnedRootFixture(t, state, "removalfixture")
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		err := cleanupWindowsOwnedTrust(ctx, []ownedRoot{owned})
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("err = %v, want context.Canceled", err)
		}
		got, err := os.ReadFile(filepath.Join(owned.directory, "rootCA.pem"))
		if err != nil {
			t.Fatalf("owned root certificate was removed by a cancelled cleanup: %v", err)
		}
		if !bytes.Equal(got, owned.pem) {
			t.Fatal("owned root certificate changed during a cancelled cleanup")
		}
		if _, err := os.Stat(filepath.Join(owned.directory, "rootCA-key.pem")); err != nil {
			t.Fatalf("owned root key was removed by a cancelled cleanup: %v", err)
		}
	})

	t.Run("no roots is nil even when cancelled", func(t *testing.T) {
		ctx, cancel := context.WithCancel(context.Background())
		cancel()
		if err := cleanupWindowsOwnedTrust(ctx, nil); err != nil {
			t.Fatalf("err = %v, want nil for no roots", err)
		}
	})
}
