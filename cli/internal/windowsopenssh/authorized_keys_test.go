package windowsopenssh

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/atomicfile"
	wire "github.com/pinksaucepasta/paperboat/shared/managedssh"

	"golang.org/x/crypto/ssh"
)

func TestReconcileAuthorizedKeysUsesDedicatedPaperboatFile(t *testing.T) {
	root := filepath.Join(t.TempDir(), "ssh")
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(testQualificationSigner(t).PublicKey())))
	changed, err := ReconcileAuthorizedKeysContext(context.Background(), root, []string{key, key}, "pb:machine_1", []string{"paperboat:user_a:session_a:machine_1"})
	if err != nil || !changed {
		t.Fatalf("initial reconcile changed=%t err=%v", changed, err)
	}
	path := filepath.Join(root, "authorized_keys", "paperboat")
	body, err := os.ReadFile(path)
	if err != nil || string(body) != wire.CATrustOptions("pb:machine_1", true)+" "+key+"\n" {
		t.Fatalf("dedicated authorized keys = %q err=%v", body, err)
	}
	if _, err := os.Stat(filepath.Join(root, ".ssh")); !os.IsNotExist(err) {
		t.Fatalf("reconciliation created a user-style .ssh directory: %v", err)
	}
	// The KRL PaperboatSshd reads (RevokedKeys) lists exactly the revoked key ID; the next answer without it empties it.
	krl, err := os.ReadFile(revokedKeysFile(root))
	if err != nil || !bytes.HasPrefix(krl, []byte("SSHKRL\n\x00")) || !bytes.Contains(krl, []byte("paperboat:user_a:session_a:machine_1")) {
		t.Fatalf("revoked keys file=%q err=%v", krl, err)
	}
	changed, err = ReconcileAuthorizedKeysContext(context.Background(), root, []string{key}, "pb:machine_1", nil)
	if err != nil || changed {
		t.Fatalf("idempotent reconcile changed=%t err=%v", changed, err)
	}
	changed, err = ReconcileAuthorizedKeysContext(context.Background(), root, nil, "", nil)
	if err != nil || !changed {
		t.Fatalf("revocation reconcile changed=%t err=%v", changed, err)
	}
	body, err = os.ReadFile(path)
	if err != nil || len(body) != 0 {
		t.Fatalf("revoked authorized keys = %q err=%v", body, err)
	}
	if krl, err := os.ReadFile(revokedKeysFile(root)); err != nil || bytes.Contains(krl, []byte("paperboat:")) {
		t.Fatalf("emptied revoked keys file=%q err=%v", krl, err)
	}
	if _, err := ReconcileAuthorizedKeysContext(context.Background(), root, []string{key}, "pb:machine_1", []string{"not-a-key-id"}); err == nil {
		t.Fatal("a revoked key ID the server never issues was written")
	}
}

// The server may list more revoked key IDs than the old 4096 cap; they all reach the KRL.
func TestReconcileAuthorizedKeysAcceptsMoreThan4096RevokedKeyIDs(t *testing.T) {
	root := filepath.Join(t.TempDir(), "ssh")
	revoked := make([]string, 5000)
	for index := range revoked {
		revoked[index] = fmt.Sprintf("paperboat:user_a:session_%05d:machine_1", index)
	}
	ca := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(testQualificationSigner(t).PublicKey())))
	if _, err := ReconcileAuthorizedKeysContext(context.Background(), root, []string{ca}, "pb:machine_1", revoked); err != nil {
		t.Fatalf("5000 revoked key IDs: %v", err)
	}
	if krl, err := os.ReadFile(revokedKeysFile(root)); err != nil || !bytes.Contains(krl, []byte(revoked[4999])) {
		t.Fatalf("revoked keys file lacks the 5000th key ID: err=%v", err)
	}
}

// Setup creates the KRL empty before sshd reads its config: a missing RevokedKeys file refuses every key login.
func TestProtectManagedKeysCreatesAnEmptyRevokedKeysFile(t *testing.T) {
	root := filepath.Join(t.TempDir(), "ssh")
	if err := protectManagedKeys(context.Background(), root); err != nil {
		t.Fatal(err)
	}
	krl, err := os.ReadFile(revokedKeysFile(root))
	if err != nil || !bytes.HasPrefix(krl, []byte("SSHKRL\n\x00")) || bytes.Contains(krl, []byte("paperboat:")) {
		t.Fatalf("revoked keys file after setup=%q err=%v", krl, err)
	}
}

func TestReconcileAuthorizedKeysHonorsCanceledContextBeforeWriting(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	root := filepath.Join(t.TempDir(), "ssh")
	if _, err := ReconcileAuthorizedKeysContext(ctx, root, nil, "", nil); !errors.Is(err, context.Canceled) {
		t.Fatalf("error=%v, want context canceled", err)
	}
	if _, err := os.Stat(root); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("canceled reconciliation created state: %v", err)
	}
}

// Report §4 T2: the len(caKeys) > MaxUserCAs guard (authorized_keys.go:33) fired before any file work and
// had no test: an over-limit CA set must be refused as ErrInvalidConfig with the trusted file untouched.
func TestReconcileAuthorizedKeysRejectsMoreThanMaxUserCAsWithoutChangingFile(t *testing.T) {
	root := filepath.Join(t.TempDir(), "ssh")
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(testQualificationSigner(t).PublicKey())))
	// Seed the trusted file directly: the length guard fires before any lock or write, and a real reconcile
	// fixture would need the SYSTEM-owned descriptor (the elevated-listed siblings' problem, §4 T2 fix).
	path := filepath.Join(root, "authorized_keys", "paperboat")
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		t.Fatal(err)
	}
	before := []byte("already trusted\n")
	if err := os.WriteFile(path, before, 0o600); err != nil {
		t.Fatal(err)
	}
	keys := make([]string, wire.MaxUserCAs+1)
	for i := range keys {
		keys[i] = key
	}
	changed, err := ReconcileAuthorizedKeysContext(context.Background(), root, keys, "pb:machine_1", nil)
	if changed || !errors.Is(err, ErrInvalidConfig) {
		t.Fatalf("over-limit CA set: changed=%t err=%v, want ErrInvalidConfig", changed, err)
	}
	after, err := os.ReadFile(path)
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("authorized keys changed after over-limit set: before=%q after=%q err=%v", before, after, err)
	}
}

func TestReconcileAuthorizedKeysRejectsInvalidReplacementWithoutChangingFile(t *testing.T) {
	root := filepath.Join(t.TempDir(), "ssh")
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(testQualificationSigner(t).PublicKey())))
	if _, err := ReconcileAuthorizedKeysContext(context.Background(), root, []string{key}, "pb:machine_1", nil); err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(root, "authorized_keys", "paperboat")
	before, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := ReconcileAuthorizedKeysContext(context.Background(), root, []string{"ssh-ed25519 not-a-key"}, "pb:machine_1", nil); err == nil {
		t.Fatal("invalid replacement was accepted")
	}
	after, err := os.ReadFile(path)
	if err != nil || string(after) != string(before) {
		t.Fatalf("authorized keys changed after invalid replacement: before=%q after=%q err=%v", before, after, err)
	}
}

// Removing every CA writes the CA file before the emptied KRL: a failure between the two never leaves a CA trusted
// without its revocations. Adding CAs writes the KRL first for the same reason.
func TestReconcileAuthorizedKeysNeverTrustsACAWithoutItsRevocations(t *testing.T) {
	root := filepath.Join(t.TempDir(), "ssh")
	key := strings.TrimSpace(string(ssh.MarshalAuthorizedKey(testQualificationSigner(t).PublicKey())))
	failed, failing := errors.New("disk full"), false
	previous := writeManagedFile
	t.Cleanup(func() { writeManagedFile = previous })
	writeManagedFile = func(path string, data []byte, options atomicfile.Options) error {
		if failing && path == revokedKeysFile(root) {
			return failed
		}
		return previous(path, data, withoutServiceSecurity(options))
	}
	if _, err := ReconcileAuthorizedKeysContext(context.Background(), root, []string{key}, "pb:machine_1", []string{"paperboat:user_a:session_a:machine_1"}); err != nil {
		t.Fatal(err)
	}
	krl, _ := os.ReadFile(revokedKeysFile(root))
	failing = true
	if _, err := ReconcileAuthorizedKeysContext(context.Background(), root, nil, "", nil); !errors.Is(err, failed) {
		t.Fatalf("emptying with a failing KRL write: %v", err)
	}
	if body, _ := os.ReadFile(filepath.Join(root, "authorized_keys", "paperboat")); len(body) != 0 {
		t.Fatalf("the CA stayed trusted: %q", body)
	}
	if now, _ := os.ReadFile(revokedKeysFile(root)); !bytes.Equal(now, krl) {
		t.Fatal("the KRL changed")
	}
	if _, err := ReconcileAuthorizedKeysContext(context.Background(), root, []string{key}, "pb:machine_1", nil); !errors.Is(err, failed) {
		t.Fatalf("adding a CA with a failing KRL write: %v", err)
	}
	if body, _ := os.ReadFile(filepath.Join(root, "authorized_keys", "paperboat")); len(body) != 0 {
		t.Fatalf("a CA was trusted before its KRL: %q", body)
	}
}
