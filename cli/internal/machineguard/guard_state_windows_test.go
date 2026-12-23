//go:build windows

package machineguard

import (
	"crypto/rand"
	"encoding/hex"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
	"github.com/pinksaucepasta/paperboat/cli/internal/windows/elevation"
)

// This gate must run in the same ordinary elevated administrator context as
// pb install, not in the scheduled LocalSystem runtime. It never adds trust.
func TestElevatedAdministratorLocalCAState(t *testing.T) {
	if os.Getenv("PB_TEST_ELEVATED_LOCAL_CA") != "1" {
		t.Skip("opt-in native elevated administrator gate")
	}
	if !elevation.IsCurrentProcessElevated() {
		t.Fatal("run as an elevated administrator")
	}
	if err := requirePrivilege(); err == nil {
		t.Fatal("gate must run as elevated administrator, not LocalSystem")
	}
	var nonce [12]byte
	if _, err := rand.Read(nonce[:]); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(os.Getenv("ProgramData"), "Paperboat", ".local-ca-installer-test-"+hex.EncodeToString(nonce[:]))
	if err := protectedDirectory(dir, 0700); err != nil {
		t.Fatal(err)
	}
	defer os.RemoveAll(dir)
	caDir := filepath.Join(dir, "certificates", localRootName)
	if err := protectedDirectory(caDir, 0700); err != nil {
		t.Fatal(err)
	}
	ca, err := splitdns.LoadOrCreateRoot(caDir)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ca.RevocationList(time.Now()); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"rootCA.pem", "rootCA-key.pem", "rootCA.crl"} {
		path := filepath.Join(caDir, name)
		info, err := os.Lstat(path)
		if err != nil {
			t.Fatal(err)
		}
		if err := validateOwnedRootStateFile(path, name, info); err != nil {
			t.Fatalf("installer state not acceptable to guard (%s): %v", name, err)
		}
	}
	journal := filepath.Join(dir, "browser-domains.json")
	if err := writeGuardState(journal, ca.CertPEM()); err != nil {
		t.Fatal(err)
	}
	info, err := os.Lstat(journal)
	if err != nil {
		t.Fatal(err)
	}
	if err := validateOwnedRootStateFile(journal, "browser-domains.json", info); err != nil {
		t.Fatal(err)
	}
	if _, err := splitdns.LoadOrCreateRoot(caDir); err != nil {
		t.Fatalf("restart cannot recover installer CA: %v", err)
	}
}
