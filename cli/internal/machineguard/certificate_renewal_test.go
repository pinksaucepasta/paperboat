//go:build linux || darwin || windows

package machineguard

import (
	"crypto/rand"
	"crypto/x509"
	"encoding/pem"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

func renewalFixture(t *testing.T, days int, namespace ...string) (string, string, []byte) {
	t.Helper()
	directory := t.TempDir()
	domain := testBrowserDomain
	if len(namespace) > 0 {
		domain = namespace[0]
	}
	ca, err := splitdns.LoadOrCreateConstrainedCA(directory, domain)
	if err != nil {
		t.Fatal(err)
	}
	keyPEM, err := os.ReadFile(filepath.Join(directory, "rootCA-key.pem"))
	if err != nil {
		t.Fatal(err)
	}
	keyBlock, _ := pem.Decode(keyPEM)
	key, err := x509.ParsePKCS1PrivateKey(keyBlock.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	block, _ := pem.Decode(ca.CertPEM())
	root, err := x509.ParseCertificate(block.Bytes)
	if err != nil {
		t.Fatal(err)
	}
	root.NotAfter = time.Now().Add(time.Duration(days) * 24 * time.Hour)
	der, err := x509.CreateCertificate(rand.Reader, root, root, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	public := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der})
	if err := os.WriteFile(filepath.Join(directory, "rootCA.pem"), public, 0644); err != nil {
		t.Fatal(err)
	}
	return directory, filepath.Join(t.TempDir(), "local-ca-renewal.pem"), public
}
