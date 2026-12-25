//go:build darwin || linux

package config

import (
	"bytes"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/environmente2ee"
	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol"
	"github.com/pinksaucepasta/paperboat/shared/vaultprotocol/vaultprotocoltest"
)

type keychainVaultTestSecretStore struct {
	mu         sync.Mutex
	values     map[string]string
	failDelete bool
	getErr     error
}

func (s *keychainVaultTestSecretStore) Set(ref, value string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.values == nil {
		s.values = make(map[string]string)
	}
	s.values[ref] = value
	return nil
}

func (s *keychainVaultTestSecretStore) Get(ref string) (string, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.getErr != nil {
		return "", s.getErr
	}
	value, ok := s.values[ref]
	if !ok {
		return "", ErrSecretNotFound
	}
	return value, nil
}

func (s *keychainVaultTestSecretStore) Delete(ref string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.failDelete {
		return errors.New("injected wrapping-key deletion failure")
	}
	delete(s.values, ref)
	return nil
}

func (s *keychainVaultTestSecretStore) snapshot() map[string]string {
	s.mu.Lock()
	defer s.mu.Unlock()
	copy := make(map[string]string, len(s.values))
	for ref, value := range s.values {
		copy[ref] = value
	}
	return copy
}

func (s *keychainVaultTestSecretStore) setValue(ref, value string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.values == nil {
		s.values = make(map[string]string)
	}
	s.values[ref] = value
}

func (s *keychainVaultTestSecretStore) deleteValue(ref string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	delete(s.values, ref)
}

func newKeychainVaultTestStore(t *testing.T) (keychainVaultStore, *keychainVaultTestSecretStore, string, string) {
	t.Helper()
	directory := t.TempDir()
	if err := os.Chmod(directory, 0o700); err != nil {
		t.Fatal(err)
	}
	secrets := &keychainVaultTestSecretStore{values: make(map[string]string)}
	ref := "environment-password-vault-v2-" + strings.Repeat("a", 32)
	return keychainVaultStore{directory: directory, keys: secrets}, secrets, directory, ref
}

func keychainVaultPath(directory, ref string) string {
	return filepath.Join(directory, ref+".sealed")
}

func requireCredentialStoreUnavailable(t *testing.T, err error) {
	t.Helper()
	if err == nil || !errors.Is(err, ErrCredentialStoreUnavailable) {
		t.Fatalf("error=%v, want ErrCredentialStoreUnavailable", err)
	}
}

func requireKeychainGetUnavailable(t *testing.T, store keychainVaultStore, ref string) {
	t.Helper()
	_, err := store.Get(ref)
	requireCredentialStoreUnavailable(t, err)
}

func TestKeychainVaultStoreRoundTripAtBoundAndSmallWrappingSecret(t *testing.T) {
	store, secrets, directory, ref := newKeychainVaultTestStore(t)
	value := strings.Repeat("v", passwordVaultRecordBytes)
	if err := store.Set(ref, value); err != nil {
		t.Fatal(err)
	}
	got, err := store.Get(ref)
	if err != nil {
		t.Fatal(err)
	}
	if got != value {
		t.Fatalf("round trip length=%d, want %d", len(got), len(value))
	}
	raw, err := os.ReadFile(keychainVaultPath(directory, ref))
	if err != nil {
		t.Fatal(err)
	}
	if len(raw) != passwordVaultRecordBytes+1+12+16 {
		t.Fatalf("sealed length=%d, want %d", len(raw), passwordVaultRecordBytes+29)
	}
	if bytes.Contains(raw, []byte(value[:64])) {
		t.Fatal("sealed file contains plaintext")
	}
	before := sha256.Sum256(raw)
	stored := secrets.snapshot()
	if len(stored) != 1 {
		t.Fatalf("underlying secret count=%d, want one wrapping key", len(stored))
	}
	wrapping, ok := stored[ref+"-wrapping-key"]
	if !ok {
		t.Fatalf("underlying refs=%v", stored)
	}
	decoded, err := base64.RawURLEncoding.Strict().DecodeString(wrapping)
	if err != nil || len(decoded) != 32 || base64.RawURLEncoding.EncodeToString(decoded) != wrapping {
		t.Fatalf("wrapping secret is not canonical 32-byte base64: len=%d err=%v", len(decoded), err)
	}
	clear(decoded)
	requireCredentialStoreUnavailable(t, store.Set(ref, value+"x"))
	raw, err = os.ReadFile(keychainVaultPath(directory, ref))
	if err != nil {
		t.Fatal(err)
	}
	if sha256.Sum256(raw) != before {
		t.Fatal("oversize Set replaced the current sealed value")
	}
}

type secureKeychainVaultTestStore struct{ keychainVaultStore }

func (secureKeychainVaultTestStore) EnvironmentSecureStore() {}

// The new key of the largest team, every field at its protocol maximum, is saved before it is sent and read back after a crash.
func TestPasswordVaultCustodyHoldsTheNewKeyOfTheLargestTeam(t *testing.T) {
	issuer, accountID := "https://api.example.test", "account_1"
	keychain, _, _, _ := newKeychainVaultTestStore(t)
	store := ProfileStore{Path: t.TempDir(), Secrets: secureKeychainVaultTestStore{keychain}}
	request, err := json.Marshal(vaultprotocoltest.LargestTeamRotate(vaultprotocol.MaximumTeamMembers))
	if err != nil {
		t.Fatal(err)
	}
	envelope, head := passwordVaultTestEnvelope(t, issuer, accountID, 1, environmente2ee.DocumentID{})
	pendingEnvelope, pendingHead := passwordVaultTestEnvelope(t, issuer, accountID, 2, head.ID)
	record := PasswordVaultRecord{Head: head, Envelope: envelope, Payload: passwordVaultTestPayload(t, envelope, head),
		Pending:   &PasswordVaultPending{Head: pendingHead, Envelope: pendingEnvelope, Payload: passwordVaultTestPayload(t, pendingEnvelope, pendingHead)},
		Operation: &VaultOperation{Kind: "team-rotate", OwnerKind: "team", OwnerID: "team_1", Request: request}}
	if err := store.SavePasswordVault(record); err != nil {
		t.Fatalf("save a request of %d bytes: %v", len(request), err)
	}
	loaded, err := store.LoadPasswordVault(issuer, accountID)
	if err != nil {
		t.Fatalf("load a request of %d bytes: %v", len(request), err)
	}
	defer loaded.Clear()
	if loaded.Operation == nil || !bytes.Equal(loaded.Operation.Request, request) || loaded.Pending == nil || loaded.Pending.Head != pendingHead {
		t.Fatal("the pending key change did not survive")
	}
	record.Operation.Kind = "records-put"
	if err := store.SavePasswordVault(record); !errors.Is(err, ErrPasswordVaultInvalid) {
		t.Fatalf("another operation got the size of a team's key change: %v", err)
	}
}

func TestKeychainVaultDoesNotReplaceAfterMixedMissingAndKeychainFailure(t *testing.T) {
	store, secrets, directory, ref := newKeychainVaultTestStore(t)
	secrets.getErr = errors.Join(ErrSecretNotFound, syscall.EIO)
	err := store.Set(ref, "encrypted custody")
	if err == nil || !errors.Is(err, syscall.EIO) || !errors.Is(err, ErrCredentialStoreUnavailable) {
		t.Fatalf("mixed wrapping-key failure = %v", err)
	}
	if strings.Contains(err.Error(), "EIO") || len(secrets.snapshot()) != 0 {
		t.Fatalf("provider text escaped or a replacement key was stored: %v", err)
	}
	if _, err := os.Stat(keychainVaultPath(directory, ref)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("vault file created after mixed read failure: %v", err)
	}
}

func TestKeychainVaultStoreTamperSubstitutionAndMissingWrappingKeyFailClosed(t *testing.T) {
	store, secrets, directory, ref := newKeychainVaultTestStore(t)
	if err := store.Set(ref, "authenticated value"); err != nil {
		t.Fatal(err)
	}
	path := keychainVaultPath(directory, ref)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	tampered := bytes.Clone(original)
	tampered[len(tampered)-1] ^= 1
	if err := os.WriteFile(path, tampered, 0o600); err != nil {
		t.Fatal(err)
	}
	requireKeychainGetUnavailable(t, store, ref)
	if err := os.WriteFile(path, original, 0o600); err != nil {
		t.Fatal(err)
	}
	clear(tampered)

	stored := secrets.snapshot()
	originalWrapping := stored[ref+"-wrapping-key"]
	substitute := base64.RawURLEncoding.EncodeToString(bytes.Repeat([]byte{0x19}, 32))
	secrets.setValue(ref+"-wrapping-key", substitute)
	requireKeychainGetUnavailable(t, store, ref)
	secrets.setValue(ref+"-wrapping-key", originalWrapping)
	secrets.deleteValue(ref + "-wrapping-key")
	requireKeychainGetUnavailable(t, store, ref)
	clear(original)
}

func TestKeychainVaultStoreRejectsLooseModesAndSymlinks(t *testing.T) {
	store, _, directory, ref := newKeychainVaultTestStore(t)
	if err := store.Set(ref, "protected value"); err != nil {
		t.Fatal(err)
	}
	path := keychainVaultPath(directory, ref)
	original, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(path, 0o644); err != nil {
		t.Fatal(err)
	}
	requireKeychainGetUnavailable(t, store, ref)
	requireCredentialStoreUnavailable(t, store.Set(ref, "replacement"))
	requireCredentialStoreUnavailable(t, store.Delete(ref))
	current, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(original, current) {
		t.Fatal("loose-mode operations changed the sealed file")
	}
	if err := os.Chmod(path, 0o600); err != nil {
		t.Fatal(err)
	}
	clear(original)
	clear(current)

	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	target := filepath.Join(directory, "untrusted-target")
	if err := os.WriteFile(target, []byte("not a sealed vault"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, path); err != nil {
		t.Fatal(err)
	}
	if _, err := store.Get(ref); err == nil {
		t.Fatal("Get followed a sealed-file symlink")
	}
	if err := store.Set(ref, "replacement"); err == nil {
		t.Fatal("Set accepted a sealed-file symlink")
	}
	if err := store.Delete(ref); err == nil {
		t.Fatal("Delete accepted a sealed-file symlink")
	}
	if targetValue, err := os.ReadFile(target); err != nil || string(targetValue) != "not a sealed vault" {
		t.Fatalf("symlink target changed: %q err=%v", targetValue, err)
	}
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}

	linkedParent := filepath.Join(t.TempDir(), "credentials-link")
	if err := os.Symlink(directory, linkedParent); err != nil {
		t.Fatal(err)
	}
	linkedStore := keychainVaultStore{directory: linkedParent, keys: store.keys}
	if err := linkedStore.Set(ref, "replacement"); err == nil {
		t.Fatal("Set accepted a symlinked credential directory")
	}
	if err := os.Chmod(directory, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := store.Set(ref, "replacement"); err == nil {
		t.Fatal("Set accepted a loose credential directory")
	}
}

func TestKeychainVaultStoreDeletePartialFailureAndRecreation(t *testing.T) {
	store, secrets, directory, ref := newKeychainVaultTestStore(t)
	if err := store.Set(ref, "first value"); err != nil {
		t.Fatal(err)
	}
	secrets.failDelete = true
	if err := store.Delete(ref); err == nil {
		t.Fatal("Delete hid wrapping-key deletion failure")
	}
	secrets.failDelete = false
	if _, err := os.Stat(keychainVaultPath(directory, ref)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sealed file after partial delete: %v", err)
	}
	if err := store.Set(ref, "recovered value"); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get(ref); err != nil || got != "recovered value" {
		t.Fatalf("recovered value=%q err=%v", got, err)
	}
	if err := store.Delete(ref); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(keychainVaultPath(directory, ref)); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("sealed file after delete: %v", err)
	}
	if _, err := store.Get(ref); !errors.Is(err, ErrSecretNotFound) {
		t.Fatalf("missing sealed value error=%v", err)
	}
	if _, ok := secrets.snapshot()[ref+"-wrapping-key"]; ok {
		t.Fatal("Delete retained the wrapping key")
	}
	if err := store.Set(ref, "new value"); err != nil {
		t.Fatal(err)
	}
	if got, err := store.Get(ref); err != nil || got != "new value" {
		t.Fatalf("recreated value=%q err=%v", got, err)
	}
}

func TestKeychainVaultStoreSerializesConcurrentWritersAndReaders(t *testing.T) {
	store, _, _, ref := newKeychainVaultTestStore(t)
	if err := store.Set(ref, "seed"); err != nil {
		t.Fatal(err)
	}
	const workers = 8
	const iterations = 16
	errorsCh := make(chan error, workers)
	var wait sync.WaitGroup
	wait.Add(workers)
	for worker := 0; worker < workers; worker++ {
		worker := worker
		go func() {
			defer wait.Done()
			for iteration := 0; iteration < iterations; iteration++ {
				value := fmt.Sprintf("worker-%d-%d", worker, iteration)
				if err := store.Set(ref, value); err != nil {
					errorsCh <- err
					return
				}
				got, err := store.Get(ref)
				if err != nil {
					errorsCh <- err
					return
				}
				if got == "" || !strings.HasPrefix(got, "worker-") {
					errorsCh <- fmt.Errorf("unexpected concurrent value %q", got)
					return
				}
			}
		}()
	}
	wait.Wait()
	close(errorsCh)
	for err := range errorsCh {
		t.Fatal(err)
	}
}

func TestKeychainVaultReferenceValidation(t *testing.T) {
	store, _, _, valid := newKeychainVaultTestStore(t)
	for _, ref := range []string{
		"", "environment-password-vault-v2-", "environment-password-vault-v2-" + strings.Repeat("A", 32),
		"environment-password-vault-v2-" + strings.Repeat("a", 31), "environment-password-vault-v2-" + strings.Repeat("g", 32),
	} {
		if keychainVaultReference(ref) {
			t.Fatalf("invalid reference accepted: %q", ref)
		}
		if err := store.Set(ref, "value"); !errors.Is(err, ErrCredentialStoreUnavailable) {
			t.Fatalf("Set(%q) error=%v", ref, err)
		}
	}
	if !keychainVaultReference(valid) {
		t.Fatalf("valid reference rejected: %q", valid)
	}
}
