//go:build linux || darwin

package machineguard

import (
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

// The system's own verifier takes the root as made: its key usage (server certificates only) and path length must not break a chain.
func TestSystemVerifierAcceptsTheRoot(t *testing.T) {
	ca, err := splitdns.LoadOrCreateRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	leaf, _, err := ca.IssueCertificateFor("home.example.com", []string{"laptop.home.example.com", "*.laptop.home.example.com"})
	if err != nil {
		t.Fatal(err)
	}
	directory := t.TempDir()
	rootPath, leafPath := filepath.Join(directory, "root.pem"), filepath.Join(directory, "leaf.pem")
	for path, data := range map[string][]byte{rootPath: ca.CertPEM(), leafPath: leaf} {
		if err := os.WriteFile(path, data, 0o600); err != nil {
			t.Fatal(err)
		}
	}
	command := []string{"openssl", "verify", "-x509_strict", "-purpose", "sslserver", "-verify_hostname", "3000.laptop.home.example.com", "-CAfile", rootPath, leafPath}
	if runtime.GOOS == "darwin" {
		command = []string{"/usr/bin/security", "verify-cert", "-c", leafPath, "-r", rootPath, "-p", "ssl", "-s", "3000.laptop.home.example.com", "-L", "-R", "offline"}
	} else if _, err := exec.LookPath("openssl"); err != nil {
		t.Skip("openssl is not installed")
	}
	if output, err := exec.Command(command[0], command[1:]...).CombinedOutput(); err != nil {
		t.Fatalf("%v: %v\n%s", command, err, output)
	}
}
