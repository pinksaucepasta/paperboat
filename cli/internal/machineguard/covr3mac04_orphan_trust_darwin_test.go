//go:build darwin

package machineguard

import (
	"bytes"
	"context"
	"crypto/ed25519"
	"crypto/rand"
	"crypto/sha1"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/hex"
	"encoding/pem"
	"errors"
	"fmt"
	"math/big"
	"sort"
	"strings"
	"testing"
	"time"
)

type covR3mac04TrustCall struct {
	covR3mac04Name string
	covR3mac04Args []string
}

// covR3mac04SequenceRunner replays find-certificate inventories (and errors)
// by call index and records every security invocation.
type covR3mac04SequenceRunner struct {
	covR3mac04Inventories [][]byte
	covR3mac04FindErrs    []error
	covR3mac04DeleteErr   error
	covR3mac04OnFind      func(int)
	covR3mac04FindCalls   int
	covR3mac04Calls       []covR3mac04TrustCall
}

func (covR3mac04Runner *covR3mac04SequenceRunner) covR3mac04Run(_ context.Context, covR3mac04Name string, covR3mac04Args ...string) ([]byte, error) {
	covR3mac04Runner.covR3mac04Calls = append(covR3mac04Runner.covR3mac04Calls, covR3mac04TrustCall{
		covR3mac04Name: covR3mac04Name,
		covR3mac04Args: append([]string(nil), covR3mac04Args...),
	})
	if len(covR3mac04Args) > 0 && covR3mac04Args[0] == "find-certificate" {
		covR3mac04Index := covR3mac04Runner.covR3mac04FindCalls
		covR3mac04Runner.covR3mac04FindCalls++
		if covR3mac04Runner.covR3mac04OnFind != nil {
			covR3mac04Runner.covR3mac04OnFind(covR3mac04Index)
		}
		if covR3mac04Index < len(covR3mac04Runner.covR3mac04FindErrs) && covR3mac04Runner.covR3mac04FindErrs[covR3mac04Index] != nil {
			return nil, covR3mac04Runner.covR3mac04FindErrs[covR3mac04Index]
		}
		if covR3mac04Index < len(covR3mac04Runner.covR3mac04Inventories) {
			return covR3mac04Runner.covR3mac04Inventories[covR3mac04Index], nil
		}
		return nil, nil
	}
	if len(covR3mac04Args) > 0 && covR3mac04Args[0] == "delete-certificate" {
		if covR3mac04Runner.covR3mac04DeleteErr != nil {
			return nil, covR3mac04Runner.covR3mac04DeleteErr
		}
		return nil, nil
	}
	return nil, fmt.Errorf("unexpected trust command %q %v", covR3mac04Name, covR3mac04Args)
}

func (covR3mac04Runner *covR3mac04SequenceRunner) covR3mac04DeleteCalls() []covR3mac04TrustCall {
	var covR3mac04Deletes []covR3mac04TrustCall
	for _, covR3mac04Call := range covR3mac04Runner.covR3mac04Calls {
		if len(covR3mac04Call.covR3mac04Args) > 0 && covR3mac04Call.covR3mac04Args[0] == "delete-certificate" {
			covR3mac04Deletes = append(covR3mac04Deletes, covR3mac04Call)
		}
	}
	return covR3mac04Deletes
}

func covR3mac04FingerprintOfDER(covR3mac04DER []byte) string {
	covR3mac04Digest := sha1.Sum(covR3mac04DER)
	return strings.ToUpper(hex.EncodeToString(covR3mac04Digest[:]))
}

func covR3mac04SortedFingerprints(covR3mac04Roots []ownedRoot) []string {
	covR3mac04Fingerprints := make([]string, 0, len(covR3mac04Roots))
	for _, covR3mac04Root := range covR3mac04Roots {
		covR3mac04Fingerprints = append(covR3mac04Fingerprints, covR3mac04FingerprintOfDER(covR3mac04Root.certificate.Raw))
	}
	sort.Strings(covR3mac04Fingerprints)
	return covR3mac04Fingerprints
}

func covR3mac04AssertStringSlicesEqual(t *testing.T, covR3mac04Label string, covR3mac04Got, covR3mac04Want []string) {
	t.Helper()
	if len(covR3mac04Got) != len(covR3mac04Want) {
		t.Fatalf("%s: got %v want %v", covR3mac04Label, covR3mac04Got, covR3mac04Want)
	}
	for covR3mac04Index := range covR3mac04Want {
		if covR3mac04Got[covR3mac04Index] != covR3mac04Want[covR3mac04Index] {
			t.Fatalf("%s: got %v want %v", covR3mac04Label, covR3mac04Got, covR3mac04Want)
		}
	}
}

func covR3mac04ConcatPEM(covR3mac04Parts ...[]byte) []byte {
	var covR3mac04Out []byte
	for _, covR3mac04Part := range covR3mac04Parts {
		covR3mac04Out = append(covR3mac04Out, covR3mac04Part...)
	}
	return covR3mac04Out
}

// covR3mac04ForeignCertPEM is a valid certificate with Paperboat's CN but a
// foreign organisation and no constrained namespace: parsed, never owned.
func covR3mac04ForeignCertPEM(t *testing.T) []byte {
	t.Helper()
	covR3mac04PublicKey, covR3mac04PrivateKey, covR3mac04Err := ed25519.GenerateKey(rand.Reader)
	if covR3mac04Err != nil {
		t.Fatal(covR3mac04Err)
	}
	covR3mac04Template := &x509.Certificate{
		SerialNumber:          big.NewInt(7),
		Subject:               pkix.Name{CommonName: "Paperboat Local Root CA", Organization: []string{"Foreign Desktop CA"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	covR3mac04DER, covR3mac04Err := x509.CreateCertificate(rand.Reader, covR3mac04Template, covR3mac04Template, covR3mac04PublicKey, covR3mac04PrivateKey)
	if covR3mac04Err != nil {
		t.Fatal(covR3mac04Err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: covR3mac04DER})
}

func TestCovR3Mac04PurgeDarwinOrphanTrustFailures(t *testing.T) {
	covR3mac04Sentinel := errors.New("covR3mac04 sentinel trust failure")

	t.Run("successDeletesOnlyOwnedSorted", func(t *testing.T) {
		covR3mac04State := t.TempDir()
		covR3mac04First := createOwnedRootFixture(t, covR3mac04State, "one.example.test")
		covR3mac04Second := createOwnedRootFixture(t, covR3mac04State, "two.example.test")
		covR3mac04Runner := &covR3mac04SequenceRunner{covR3mac04Inventories: [][]byte{
			covR3mac04ConcatPEM(covR3mac04Second.pem, covR3mac04ForeignCertPEM(t), covR3mac04First.pem),
			nil,
		}}
		if covR3mac04Err := purgeDarwinOrphanTrust(context.Background(), covR3mac04Runner.covR3mac04Run); covR3mac04Err != nil {
			t.Fatalf("orphan trust success: %v", covR3mac04Err)
		}
		if covR3mac04Runner.covR3mac04FindCalls != 2 {
			t.Fatalf("find calls = %d, want first scan plus confirmation scan", covR3mac04Runner.covR3mac04FindCalls)
		}
		covR3mac04Deletes := covR3mac04Runner.covR3mac04DeleteCalls()
		covR3mac04Want := covR3mac04SortedFingerprints([]ownedRoot{covR3mac04First, covR3mac04Second})
		if len(covR3mac04Deletes) != len(covR3mac04Want) {
			t.Fatalf("delete calls = %v, want fingerprints %v", covR3mac04Deletes, covR3mac04Want)
		}
		for covR3mac04Index, covR3mac04Call := range covR3mac04Deletes {
			if covR3mac04Call.covR3mac04Name != "/usr/bin/security" {
				t.Fatalf("delete call name = %q, want /usr/bin/security", covR3mac04Call.covR3mac04Name)
			}
			covR3mac04AssertStringSlicesEqual(t, "delete args", covR3mac04Call.covR3mac04Args,
				[]string{"delete-certificate", "-Z", covR3mac04Want[covR3mac04Index], darwinSystemKeychain})
		}
	})

	t.Run("foreignOnlySkipsSecondScan", func(t *testing.T) {
		covR3mac04Runner := &covR3mac04SequenceRunner{covR3mac04Inventories: [][]byte{covR3mac04ForeignCertPEM(t)}}
		if covR3mac04Err := purgeDarwinOrphanTrust(context.Background(), covR3mac04Runner.covR3mac04Run); covR3mac04Err != nil {
			t.Fatalf("foreign-only orphan trust: %v", covR3mac04Err)
		}
		if covR3mac04Runner.covR3mac04FindCalls != 1 {
			t.Fatalf("find calls = %d, want exactly 1 with no owned roots", covR3mac04Runner.covR3mac04FindCalls)
		}
		if covR3mac04Deletes := covR3mac04Runner.covR3mac04DeleteCalls(); len(covR3mac04Deletes) != 0 {
			t.Fatalf("foreign-only delete calls = %v, want none", covR3mac04Deletes)
		}
	})

	t.Run("inspectFailure", func(t *testing.T) {
		covR3mac04Runner := &covR3mac04SequenceRunner{covR3mac04FindErrs: []error{covR3mac04Sentinel}}
		covR3mac04Err := purgeDarwinOrphanTrust(context.Background(), covR3mac04Runner.covR3mac04Run)
		if !errors.Is(covR3mac04Err, covR3mac04Sentinel) {
			t.Fatalf("inspect failure error = %v, want wrapped sentinel", covR3mac04Err)
		}
		if covR3mac04Err == nil || !strings.Contains(covR3mac04Err.Error(), "inspect orphaned machine guard trust") {
			t.Fatalf("inspect failure not labelled: %v", covR3mac04Err)
		}
		if covR3mac04Deletes := covR3mac04Runner.covR3mac04DeleteCalls(); len(covR3mac04Deletes) != 0 {
			t.Fatalf("inspect failure delete calls = %v, want none", covR3mac04Deletes)
		}
	})

	t.Run("deleteFailure", func(t *testing.T) {
		covR3mac04State := t.TempDir()
		covR3mac04Owned := createOwnedRootFixture(t, covR3mac04State, "one.example.test")
		covR3mac04Runner := &covR3mac04SequenceRunner{
			covR3mac04Inventories: [][]byte{covR3mac04Owned.pem},
			covR3mac04DeleteErr:   covR3mac04Sentinel,
		}
		covR3mac04Err := purgeDarwinOrphanTrust(context.Background(), covR3mac04Runner.covR3mac04Run)
		if !errors.Is(covR3mac04Err, covR3mac04Sentinel) {
			t.Fatalf("delete failure error = %v, want wrapped sentinel", covR3mac04Err)
		}
		if covR3mac04Err == nil || !strings.Contains(covR3mac04Err.Error(), "remove orphaned machine guard trust") {
			t.Fatalf("delete failure not labelled: %v", covR3mac04Err)
		}
		covR3mac04Deletes := covR3mac04Runner.covR3mac04DeleteCalls()
		if len(covR3mac04Deletes) != 1 {
			t.Fatalf("delete calls = %v, want exactly the one owned fingerprint", covR3mac04Deletes)
		}
		covR3mac04AssertStringSlicesEqual(t, "delete args", covR3mac04Deletes[0].covR3mac04Args,
			[]string{"delete-certificate", "-Z", covR3mac04FingerprintOfDER(covR3mac04Owned.certificate.Raw), darwinSystemKeychain})
		if covR3mac04Runner.covR3mac04FindCalls != 1 {
			t.Fatalf("find calls = %d, want 1 before the delete abort", covR3mac04Runner.covR3mac04FindCalls)
		}
	})

	t.Run("rootsRemainAfterDelete", func(t *testing.T) {
		covR3mac04State := t.TempDir()
		covR3mac04Owned := createOwnedRootFixture(t, covR3mac04State, "one.example.test")
		covR3mac04Runner := &covR3mac04SequenceRunner{covR3mac04Inventories: [][]byte{covR3mac04Owned.pem, covR3mac04Owned.pem}}
		covR3mac04Err := purgeDarwinOrphanTrust(context.Background(), covR3mac04Runner.covR3mac04Run)
		if covR3mac04Err == nil || !strings.Contains(covR3mac04Err.Error(), "owned machine guard root certificates remain in the System keychain") {
			t.Fatalf("remain-after-delete error = %v, want remain refusal", covR3mac04Err)
		}
		if covR3mac04Deletes := covR3mac04Runner.covR3mac04DeleteCalls(); len(covR3mac04Deletes) != 1 {
			t.Fatalf("delete calls = %v, want 1 before the confirmation scan", covR3mac04Deletes)
		}
		if covR3mac04Runner.covR3mac04FindCalls != 2 {
			t.Fatalf("find calls = %d, want 2", covR3mac04Runner.covR3mac04FindCalls)
		}
	})

	t.Run("secondScanFailure", func(t *testing.T) {
		covR3mac04State := t.TempDir()
		covR3mac04Owned := createOwnedRootFixture(t, covR3mac04State, "one.example.test")
		covR3mac04Runner := &covR3mac04SequenceRunner{
			covR3mac04Inventories: [][]byte{covR3mac04Owned.pem},
			covR3mac04FindErrs:    []error{nil, covR3mac04Sentinel},
		}
		covR3mac04Err := purgeDarwinOrphanTrust(context.Background(), covR3mac04Runner.covR3mac04Run)
		if !errors.Is(covR3mac04Err, covR3mac04Sentinel) {
			t.Fatalf("second-scan error = %v, want sentinel", covR3mac04Err)
		}
		if covR3mac04Err != nil && strings.Contains(covR3mac04Err.Error(), "inspect orphaned machine guard trust") {
			t.Fatalf("second-scan error mislabelled as inspection: %v", covR3mac04Err)
		}
		if covR3mac04Deletes := covR3mac04Runner.covR3mac04DeleteCalls(); len(covR3mac04Deletes) != 1 {
			t.Fatalf("delete calls = %v, want 1 before the confirmation scan", covR3mac04Deletes)
		}
	})

	t.Run("contextCanceledInLoop", func(t *testing.T) {
		covR3mac04State := t.TempDir()
		covR3mac04Owned := createOwnedRootFixture(t, covR3mac04State, "one.example.test")
		covR3mac04Ctx, covR3mac04Cancel := context.WithCancel(context.Background())
		covR3mac04Runner := &covR3mac04SequenceRunner{
			covR3mac04Inventories: [][]byte{covR3mac04Owned.pem},
			covR3mac04OnFind:      func(int) { covR3mac04Cancel() },
		}
		covR3mac04Err := purgeDarwinOrphanTrust(covR3mac04Ctx, covR3mac04Runner.covR3mac04Run)
		if !errors.Is(covR3mac04Err, context.Canceled) {
			t.Fatalf("cancel-in-loop error = %v, want context.Canceled", covR3mac04Err)
		}
		if covR3mac04Deletes := covR3mac04Runner.covR3mac04DeleteCalls(); len(covR3mac04Deletes) != 0 {
			t.Fatalf("cancel-in-loop delete calls = %v, want none after cancellation", covR3mac04Deletes)
		}
		if covR3mac04Runner.covR3mac04FindCalls != 1 {
			t.Fatalf("find calls = %d, want 1", covR3mac04Runner.covR3mac04FindCalls)
		}
	})
}

func TestCovR3Mac04DarwinOwnedKeychainRootsParsing(t *testing.T) {
	covR3mac04Sentinel := errors.New("covR3mac04 sentinel runner failure")

	t.Run("dedupSortAndForeignFiltered", func(t *testing.T) {
		covR3mac04State := t.TempDir()
		covR3mac04First := createOwnedRootFixture(t, covR3mac04State, "one.example.test")
		covR3mac04Second := createOwnedRootFixture(t, covR3mac04State, "two.example.test")
		covR3mac04Inventory := covR3mac04ConcatPEM(covR3mac04Second.pem, covR3mac04ForeignCertPEM(t), covR3mac04First.pem, covR3mac04First.pem)
		covR3mac04Runner := &covR3mac04SequenceRunner{covR3mac04Inventories: [][]byte{covR3mac04Inventory}}
		covR3mac04Got, covR3mac04Err := darwinOwnedKeychainRoots(context.Background(), covR3mac04Runner.covR3mac04Run)
		if covR3mac04Err != nil {
			t.Fatalf("owned roots parsing: %v", covR3mac04Err)
		}
		covR3mac04AssertStringSlicesEqual(t, "owned fingerprints",
			covR3mac04Got, covR3mac04SortedFingerprints([]ownedRoot{covR3mac04First, covR3mac04Second}))
		if covR3mac04Runner.covR3mac04FindCalls != 1 || len(covR3mac04Runner.covR3mac04Calls) != 1 {
			t.Fatalf("runner calls = %v, want exactly one find-certificate", covR3mac04Runner.covR3mac04Calls)
		}
		if covR3mac04Runner.covR3mac04Calls[0].covR3mac04Name != "/usr/bin/security" {
			t.Fatalf("find call name = %q, want /usr/bin/security", covR3mac04Runner.covR3mac04Calls[0].covR3mac04Name)
		}
		covR3mac04AssertStringSlicesEqual(t, "find args", covR3mac04Runner.covR3mac04Calls[0].covR3mac04Args,
			[]string{"find-certificate", "-a", "-p", "-c", "Paperboat Local Root CA", darwinSystemKeychain})
	})

	t.Run("emptyInventory", func(t *testing.T) {
		covR3mac04Runner := &covR3mac04SequenceRunner{covR3mac04Inventories: [][]byte{nil}}
		covR3mac04Got, covR3mac04Err := darwinOwnedKeychainRoots(context.Background(), covR3mac04Runner.covR3mac04Run)
		if covR3mac04Err != nil || len(covR3mac04Got) != 0 {
			t.Fatalf("empty inventory got=%v err=%v, want empty and nil", covR3mac04Got, covR3mac04Err)
		}
	})

	t.Run("canceledContext", func(t *testing.T) {
		covR3mac04Runner := &covR3mac04SequenceRunner{}
		covR3mac04Ctx, covR3mac04Cancel := context.WithCancel(context.Background())
		covR3mac04Cancel()
		covR3mac04Got, covR3mac04Err := darwinOwnedKeychainRoots(covR3mac04Ctx, covR3mac04Runner.covR3mac04Run)
		if !errors.Is(covR3mac04Err, context.Canceled) || covR3mac04Got != nil {
			t.Fatalf("canceled roots got=%v err=%v, want nil and context.Canceled", covR3mac04Got, covR3mac04Err)
		}
		if len(covR3mac04Runner.covR3mac04Calls) != 0 {
			t.Fatalf("canceled roots runner calls = %v, want none", covR3mac04Runner.covR3mac04Calls)
		}
	})

	t.Run("runnerError", func(t *testing.T) {
		covR3mac04Runner := &covR3mac04SequenceRunner{covR3mac04FindErrs: []error{covR3mac04Sentinel}}
		covR3mac04Got, covR3mac04Err := darwinOwnedKeychainRoots(context.Background(), covR3mac04Runner.covR3mac04Run)
		if !errors.Is(covR3mac04Err, covR3mac04Sentinel) || covR3mac04Got != nil {
			t.Fatalf("runner error got=%v err=%v, want nil and sentinel", covR3mac04Got, covR3mac04Err)
		}
	})

	t.Run("oversizeInventory", func(t *testing.T) {
		covR3mac04Runner := &covR3mac04SequenceRunner{covR3mac04Inventories: [][]byte{bytes.Repeat([]byte("A"), (4<<20)+1)}}
		covR3mac04Got, covR3mac04Err := darwinOwnedKeychainRoots(context.Background(), covR3mac04Runner.covR3mac04Run)
		if covR3mac04Got != nil || covR3mac04Err == nil || covR3mac04Err.Error() != "machine guard root certificate inventory exceeds its bound" {
			t.Fatalf("oversize inventory got=%v err=%v, want bound refusal", covR3mac04Got, covR3mac04Err)
		}
	})

	t.Run("invalidInventoryGarbage", func(t *testing.T) {
		covR3mac04Runner := &covR3mac04SequenceRunner{covR3mac04Inventories: [][]byte{[]byte("not pem at all\n")}}
		covR3mac04Got, covR3mac04Err := darwinOwnedKeychainRoots(context.Background(), covR3mac04Runner.covR3mac04Run)
		if covR3mac04Got != nil || covR3mac04Err == nil || covR3mac04Err.Error() != "invalid System keychain certificate inventory" {
			t.Fatalf("garbage inventory got=%v err=%v, want invalid-inventory refusal", covR3mac04Got, covR3mac04Err)
		}
	})

	t.Run("invalidInventoryNonCertificateBlock", func(t *testing.T) {
		covR3mac04Inventory := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte{1, 2, 3}})
		covR3mac04Runner := &covR3mac04SequenceRunner{covR3mac04Inventories: [][]byte{covR3mac04Inventory}}
		covR3mac04Got, covR3mac04Err := darwinOwnedKeychainRoots(context.Background(), covR3mac04Runner.covR3mac04Run)
		if covR3mac04Got != nil || covR3mac04Err == nil || covR3mac04Err.Error() != "invalid System keychain certificate inventory" {
			t.Fatalf("non-certificate inventory got=%v err=%v, want invalid-inventory refusal", covR3mac04Got, covR3mac04Err)
		}
	})

	t.Run("invalidInventoryOversizeBlock", func(t *testing.T) {
		covR3mac04Inventory := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: make([]byte, (32<<10)+1)})
		covR3mac04Runner := &covR3mac04SequenceRunner{covR3mac04Inventories: [][]byte{covR3mac04Inventory}}
		covR3mac04Got, covR3mac04Err := darwinOwnedKeychainRoots(context.Background(), covR3mac04Runner.covR3mac04Run)
		if covR3mac04Got != nil || covR3mac04Err == nil || covR3mac04Err.Error() != "invalid System keychain certificate inventory" {
			t.Fatalf("oversize-block inventory got=%v err=%v, want invalid-inventory refusal", covR3mac04Got, covR3mac04Err)
		}
	})

	t.Run("unparseableCertificate", func(t *testing.T) {
		covR3mac04Inventory := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not a der certificate")})
		covR3mac04Runner := &covR3mac04SequenceRunner{covR3mac04Inventories: [][]byte{covR3mac04Inventory}}
		covR3mac04Got, covR3mac04Err := darwinOwnedKeychainRoots(context.Background(), covR3mac04Runner.covR3mac04Run)
		if covR3mac04Got != nil || covR3mac04Err == nil || covR3mac04Err.Error() != "invalid System keychain certificate" {
			t.Fatalf("unparseable certificate got=%v err=%v, want invalid-certificate refusal", covR3mac04Got, covR3mac04Err)
		}
	})

	t.Run("tooManyOwnedRoots", func(t *testing.T) {
		covR3mac04State := t.TempDir()
		var covR3mac04Inventory []byte
		for covR3mac04Index := 0; covR3mac04Index < 129; covR3mac04Index++ {
			covR3mac04Owned := createOwnedRootFixture(t, covR3mac04State, fmt.Sprintf("root%d.example.test", covR3mac04Index))
			covR3mac04Inventory = append(covR3mac04Inventory, covR3mac04Owned.pem...)
		}
		covR3mac04Runner := &covR3mac04SequenceRunner{covR3mac04Inventories: [][]byte{covR3mac04Inventory}}
		covR3mac04Got, covR3mac04Err := darwinOwnedKeychainRoots(context.Background(), covR3mac04Runner.covR3mac04Run)
		if covR3mac04Got != nil || covR3mac04Err == nil || covR3mac04Err.Error() != "machine guard root certificate inventory exceeds its bound" {
			t.Fatalf("129 roots got=%v err=%v, want bound refusal", covR3mac04Got, covR3mac04Err)
		}
	})
}
