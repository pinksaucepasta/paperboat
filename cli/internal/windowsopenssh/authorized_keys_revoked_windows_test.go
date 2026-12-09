//go:build windows

package windowsopenssh

import (
	"crypto/rand"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	"golang.org/x/crypto/ssh"
)

// The revocation list PaperboatSshd reads (RevokedKeys) refuses a certificate whose key ID the set revokes, while
// another certificate from the same, still trusted CA keeps working: replacing the key set alone could not do that.
// OpenSSH's own reader (ssh-keygen -Q, the code sshd's RevokedKeys uses) decides.
func TestReconciledRevocationListRefusesTheRevokedCertificate(t *testing.T) {
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		keygen = filepath.Join(os.Getenv("SystemRoot"), "System32", "OpenSSH", "ssh-keygen.exe")
		if _, statErr := os.Stat(keygen); statErr != nil {
			t.Skip("Windows OpenSSH (ssh-keygen) is not installed")
		}
	}
	root := filepath.Join(t.TempDir(), "ssh")
	ca, user := testQualificationSigner(t), testQualificationSigner(t)
	caLine := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(ca.PublicKey())))
	revoked, other := "paperboat:user_a:session_a:machine_1", "paperboat:user_b:session_b:machine_1"
	if _, err := ReconcileAuthorizedKeys(root, []string{caLine}, "pb:machine_1", []string{revoked}); err != nil {
		var failure *atomicfile.Error
		if errors.As(err, &failure) {
			t.Fatalf("%v at %s of %s: %v", err, failure.Stage, failure.Path, failure.Err)
		}
		t.Fatal(err)
	}
	check := func(keyID string) (string, error) {
		now := time.Now()
		certificate := &ssh.Certificate{Key: user.PublicKey(), CertType: ssh.UserCert, KeyId: keyID, ValidPrincipals: []string{"pb:machine_1"},
			ValidAfter: uint64(now.Add(-time.Minute).Unix()), ValidBefore: uint64(now.Add(time.Hour).Unix())}
		if err := certificate.SignCert(rand.Reader, ca); err != nil {
			t.Fatal(err)
		}
		path := filepath.Join(t.TempDir(), "cert.pub")
		if err := os.WriteFile(path, ssh.MarshalAuthorizedKey(certificate), 0o600); err != nil {
			t.Fatal(err)
		}
		output, err := exec.Command(keygen, "-Q", "-f", revokedKeysFile(root), path).CombinedOutput()
		return string(output), err
	}
	if output, err := check(revoked); err == nil || !strings.Contains(output, "REVOKED") {
		t.Fatalf("the revoked certificate passed: %v %s", err, output)
	}
	if output, err := check(other); err != nil || !strings.Contains(output, "ok") {
		t.Fatalf("another certificate of the trusted CA is refused: %v %s", err, output)
	}
	// The next whole set without the ID lifts the revocation (the set replaces the previous one).
	if _, err := ReconcileAuthorizedKeys(root, []string{caLine}, "pb:machine_1", nil); err != nil {
		t.Fatal(err)
	}
	if output, err := check(revoked); err != nil || !strings.Contains(output, "ok") {
		t.Fatalf("a revocation left out of the new set still refuses: %v %s", err, output)
	}
}
