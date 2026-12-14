//go:build windows

package machineguard

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"os"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
)

func selfSignedRootDER(t *testing.T, commonName string) []byte {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	template := &x509.Certificate{
		SerialNumber:          big.NewInt(1),
		Subject:               pkix.Name{CommonName: commonName},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
	}
	der, err := x509.CreateCertificate(rand.Reader, template, template, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	return der
}

func TestIsPaperboatLocalRootMatchesOwnedIdentityOnly(t *testing.T) {
	owned := createOwnedRootFixture(t, t.TempDir(), "active.example.test")
	if !isPaperboatLocalRoot(owned.certificate.Raw) {
		t.Fatal("guard root was not recognised")
	}
	// A foreign root sharing the common name (no owner organization, no name constraint) must survive the sweep.
	if isPaperboatLocalRoot(selfSignedRootDER(t, "Paperboat Local Root CA")) {
		t.Fatal("foreign root with the guard's common name was matched")
	}
	if isPaperboatLocalRoot(selfSignedRootDER(t, "Corporate Root")) {
		t.Fatal("foreign root was matched")
	}
	if isPaperboatLocalRoot([]byte("not a certificate")) {
		t.Fatal("unparsable material was matched")
	}
}

func TestRemoveEmptyDirectoryKeepsSharedContent(t *testing.T) {
	root := t.TempDir()
	shared := filepath.Join(root, "Paperboat")
	if err := os.MkdirAll(filepath.Join(shared, "users"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := removeEmptyDirectory(shared); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(shared); err != nil {
		t.Fatalf("non-empty directory was removed: %v", err)
	}
	empty := filepath.Join(root, "empty")
	if err := os.Mkdir(empty, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := removeEmptyDirectory(empty); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(empty); !os.IsNotExist(err) {
		t.Fatalf("empty directory was kept (err=%v)", err)
	}
	if err := removeEmptyDirectory(filepath.Join(root, "absent")); err != nil {
		t.Fatalf("absent directory: %v", err)
	}
}

// pb uninstall's guard purge on a computer where everything is already gone succeeds, twice, and changes nothing:
// WFP filters, LocalMachine roots and state are absent. Elevated only, and never where Paperboat is installed (it
// would purge that installation's guard).
func TestPurgeWindowsSucceedsWhenEverythingIsGone(t *testing.T) {
	if !elevation.IsCurrentProcessElevated() {
		t.Skip("the purge needs an elevated administrator")
	}
	if _, err := os.Lstat(filepath.Dir(DefaultStateDir)); !os.IsNotExist(err) {
		t.Skipf("Paperboat is installed here (%s): its guard is not this test's to purge", filepath.Dir(DefaultStateDir))
	}
	for run := 1; run <= 2; run++ {
		if err := Purge(t.Context()); err != nil {
			t.Fatalf("purge %d: %v", run, err)
		}
		if _, err := os.Lstat(DefaultStateDir); !os.IsNotExist(err) {
			t.Fatalf("purge %d left %s: %v", run, DefaultStateDir, err)
		}
	}
}

// L17: a failing purge step reports its finite operation code (cmd/pb uninstallCleanupOperations reads
// CleanupOperation through errors.Join and fmt.Errorf wrapping). A cancelled context fails the WFP and
// certificate steps on any runner; the state directory is then retained, so no state-removal code appears.
func TestPurgeWindowsFailuresCarryTheirCleanupOperation(t *testing.T) {
	if !elevation.IsCurrentProcessElevated() {
		t.Skip("the purge needs an elevated administrator")
	}
	if _, err := os.Lstat(filepath.Dir(DefaultStateDir)); !os.IsNotExist(err) {
		t.Skipf("Paperboat is installed here (%s): its guard is not this test's to purge", filepath.Dir(DefaultStateDir))
	}
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	err := Purge(ctx)
	got := operationsOf(err)
	if !slices.Contains(got, CleanupCertificatesCleanup) {
		t.Fatalf("Purge(cancelled) = %v; operations %v lack %s", err, got, CleanupCertificatesCleanup)
	}
	for _, operation := range got {
		if !ValidCleanupOperation(operation) {
			t.Fatalf("invalid operation %q", operation)
		}
	}
}
