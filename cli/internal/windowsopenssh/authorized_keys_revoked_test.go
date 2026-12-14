package windowsopenssh

import (
	"context"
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

// revocationChecker answers whether the KRL PaperboatSshd reads (RevokedKeys) refuses a certificate of ca with
// keyID, using OpenSSH's own reader (ssh-keygen -Q, the code sshd's RevokedKeys uses).
func revocationChecker(t *testing.T, root string) func(ca ssh.Signer, keyID string) bool {
	t.Helper()
	keygen, err := exec.LookPath("ssh-keygen")
	if err != nil {
		keygen = filepath.Join(os.Getenv("SystemRoot"), "System32", "OpenSSH", "ssh-keygen.exe")
		if _, statErr := os.Stat(keygen); statErr != nil {
			t.Skip("OpenSSH (ssh-keygen) is not installed")
		}
	}
	user := testQualificationSigner(t)
	return func(ca ssh.Signer, keyID string) bool {
		t.Helper()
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
		switch {
		case err != nil && strings.Contains(string(output), "REVOKED"):
			return true
		case err == nil && strings.Contains(string(output), "ok"):
			return false
		}
		t.Fatalf("ssh-keygen -Q: %v %s", err, output)
		return false
	}
}

func caLine(ca ssh.Signer) string {
	return strings.TrimSpace(string(ssh.MarshalAuthorizedKey(ca.PublicKey())))
}

func reconcileOrFail(t *testing.T, root string, keys []string, revoked []string) {
	t.Helper()
	if _, err := ReconcileAuthorizedKeysContext(context.Background(), root, keys, "pb:machine_1", revoked); err != nil {
		var failure *atomicfile.Error
		if errors.As(err, &failure) {
			t.Fatalf("%v at %s of %s: %v", err, failure.Stage, failure.Path, failure.Err)
		}
		t.Fatal(err)
	}
}

// The KRL refuses a certificate whose key ID the set revokes, while another certificate from the same, still
// trusted CA keeps working: replacing the key set alone could not do that.
func TestReconciledRevocationListRefusesTheRevokedCertificate(t *testing.T) {
	root := filepath.Join(t.TempDir(), "ssh")
	revokedBy := revocationChecker(t, root)
	ca := testQualificationSigner(t)
	revoked, other := "paperboat:user_a:session_a:machine_1", "paperboat:user_b:session_b:machine_1"
	reconcileOrFail(t, root, []string{caLine(ca)}, []string{revoked})
	if !revokedBy(ca, revoked) {
		t.Fatal("the revoked certificate passed")
	}
	if revokedBy(ca, other) {
		t.Fatal("another certificate of the trusted CA is refused")
	}
	// The next whole set without the ID lifts the revocation (the set replaces the previous one).
	reconcileOrFail(t, root, []string{caLine(ca)}, nil)
	if revokedBy(ca, revoked) {
		t.Fatal("a revocation left out of the new set still refuses")
	}
}

// Rotating from CA A to CA B: the KRL written before the key file covers A too, so a revoked certificate of A stays
// refused while the old file still trusts A, and when the key file write fails and A stays trusted.
func TestRevocationCoversTheRetiringCAWhileItIsTrusted(t *testing.T) {
	root := filepath.Join(t.TempDir(), "ssh")
	revokedBy := revocationChecker(t, root)
	retiring, next := testQualificationSigner(t), testQualificationSigner(t)
	revoked := "paperboat:user_a:session_a:machine_1"
	reconcileOrFail(t, root, []string{caLine(retiring)}, nil)

	keyFile := filepath.Join(root, "authorized_keys", "paperboat")
	failure := errors.New("disk full")
	original := writeManagedFile
	writeManagedFile = func(path string, data []byte, options atomicfile.Options) error {
		if path == keyFile {
			return failure
		}
		return original(path, data, options)
	}
	_, err := ReconcileAuthorizedKeysContext(context.Background(), root, []string{caLine(next)}, "pb:machine_1", []string{revoked})
	writeManagedFile = original
	if !errors.Is(err, failure) {
		t.Fatalf("reconcile with a failing key file write: %v", err)
	}
	if body, err := os.ReadFile(keyFile); err != nil || !strings.Contains(string(body), caLine(retiring)) {
		t.Fatalf("the old key file (still trusting the retiring CA) changed: %v", err)
	}
	if !revokedBy(retiring, revoked) {
		t.Fatal("a revoked certificate of the still trusted retiring CA passed after a failed key file write")
	}

	reconcileOrFail(t, root, []string{caLine(next)}, []string{revoked})
	if !revokedBy(next, revoked) || !revokedBy(retiring, revoked) {
		t.Fatal("the rotation's KRL does not cover both CAs")
	}
	// Once the key file names only the new CA, the next KRL covers only it.
	reconcileOrFail(t, root, []string{caLine(next)}, []string{revoked})
	if revokedBy(retiring, revoked) || !revokedBy(next, revoked) {
		t.Fatal("after the rotation the KRL should cover exactly the trusted CA")
	}
}
