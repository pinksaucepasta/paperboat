//go:build darwin

package machineguard

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"os"
	"os/exec"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

// Restored from main 15fc66e584 purge_darwin_test.go TestPurgeDarwinRetiresOrphanCertificatesInIsolatedKeychain:
// real security enumeration and deletion in a task-owned keychain. Purge has no retained CA records, as after an
// interrupted cleanup: it removes every owned root and keeps a foreign certificate with the same common name.
func TestPurgeDarwinRetiresOrphanCertificatesInIsolatedKeychain(t *testing.T) {
	root := t.TempDir()
	keychain := filepath.Join(root, "isolated.keychain-db")
	if err := exec.Command("/usr/bin/security", "create-keychain", "-p", "task-owned-fixture", keychain).Run(); err != nil {
		t.Fatal("create isolated keychain", err)
	}
	t.Cleanup(func() {
		if err := exec.Command("/usr/bin/security", "delete-keychain", keychain).Run(); err != nil {
			t.Error("delete isolated keychain", err)
		}
	})
	if err := exec.Command("/usr/bin/security", "unlock-keychain", "-p", "task-owned-fixture", keychain).Run(); err != nil {
		t.Fatal(err)
	}
	owned, err := splitdns.LoadOrCreateConstrainedCA(filepath.Join(root, "historical"), "local.example.test")
	if err != nil {
		t.Fatal(err)
	}
	second, err := splitdns.LoadOrCreateConstrainedCA(filepath.Join(root, "second"), "private.example")
	if err != nil {
		t.Fatal(err)
	}
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	cert := &x509.Certificate{SerialNumber: big.NewInt(7), Subject: pkix.Name{CommonName: "Paperboat Local Root CA", Organization: []string{"Foreign Desktop CA"}}, NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour), IsCA: true, BasicConstraintsValid: true, KeyUsage: x509.KeyUsageCertSign}
	der, err := x509.CreateCertificate(rand.Reader, cert, cert, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	foreign := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	for i, raw := range [][]byte{owned.CertPEM(), second.CertPEM(), foreign} {
		path := filepath.Join(root, fmt.Sprintf("cert-%d.pem", i))
		if err := os.WriteFile(path, raw, 0o600); err != nil {
			t.Fatal(err)
		}
		if err := exec.Command("/usr/bin/security", "import", path, "-k", keychain).Run(); err != nil {
			t.Fatal("import fixture certificate", err)
		}
	}
	f := newDarwinPurgeFixture(t)
	run := func(ctx context.Context, name string, args ...string) ([]byte, error) {
		if name == "/usr/bin/security" {
			args = append([]string(nil), args...)
			args[len(args)-1] = keychain
			return exec.CommandContext(ctx, name, args...).Output()
		}
		return f.run(ctx, name, args...)
	}
	if err := purgeDarwin(context.Background(), darwinPurge{Paths: f.paths, Run: run, RestoreProxy: f.restoreProxy}); err != nil {
		t.Fatal("purge orphan trust", err)
	}
	if _, err := os.Lstat(f.paths.StateDir); !errors.Is(err, os.ErrNotExist) {
		t.Fatal("orphan purge retained newly provisioned lock namespace", err)
	}
	output, err := exec.Command("/usr/bin/security", "find-certificate", "-a", "-p", keychain).Output()
	if err != nil {
		t.Fatal(err)
	}
	var certificates [][]byte
	for len(bytes.TrimSpace(output)) > 0 {
		block, rest := pem.Decode(output)
		if block == nil {
			t.Fatal("invalid keychain certificate output")
		}
		certificates = append(certificates, block.Bytes)
		output = rest
	}
	if len(certificates) != 1 || !bytes.Equal(certificates[0], der) {
		t.Fatalf("purge retained owned orphan or removed foreign certificate: certificates=%d", len(certificates))
	}
}
