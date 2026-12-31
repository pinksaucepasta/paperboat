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

type testTrustCall struct {
	testName string
	testArgs []string
}

// sequenceRunner replays find-certificate inventories (and errors)
// by call index and records every security invocation.
type sequenceRunner struct {
	testInventories [][]byte
	findErrs        []error
	deleteErr       error
	onFind          func(int)
	findCalls       int
	testCalls       []testTrustCall
}

func (testRunner *sequenceRunner) testRun(_ context.Context, testName string, testArgs ...string) ([]byte, error) {
	testRunner.testCalls = append(testRunner.testCalls, testTrustCall{
		testName: testName,
		testArgs: append([]string(nil), testArgs...),
	})
	if len(testArgs) > 0 && testArgs[0] == "find-certificate" {
		testIndex := testRunner.findCalls
		testRunner.findCalls++
		if testRunner.onFind != nil {
			testRunner.onFind(testIndex)
		}
		if testIndex < len(testRunner.findErrs) && testRunner.findErrs[testIndex] != nil {
			return nil, testRunner.findErrs[testIndex]
		}
		if testIndex < len(testRunner.testInventories) {
			return testRunner.testInventories[testIndex], nil
		}
		return nil, nil
	}
	if len(testArgs) > 0 && testArgs[0] == "delete-certificate" {
		if testRunner.deleteErr != nil {
			return nil, testRunner.deleteErr
		}
		return nil, nil
	}
	return nil, fmt.Errorf("unexpected trust command %q %v", testName, testArgs)
}

func (testRunner *sequenceRunner) deleteCalls() []testTrustCall {
	var testDeletes []testTrustCall
	for _, testCall := range testRunner.testCalls {
		if len(testCall.testArgs) > 0 && testCall.testArgs[0] == "delete-certificate" {
			testDeletes = append(testDeletes, testCall)
		}
	}
	return testDeletes
}

func fingerprintOfDER(testDer []byte) string {
	testDigest := sha1.Sum(testDer)
	return strings.ToUpper(hex.EncodeToString(testDigest[:]))
}

func sortedFingerprints(testRoots []ownedRoot) []string {
	testFingerprints := make([]string, 0, len(testRoots))
	for _, testRoot := range testRoots {
		testFingerprints = append(testFingerprints, fingerprintOfDER(testRoot.certificate.Raw))
	}
	sort.Strings(testFingerprints)
	return testFingerprints
}

func assertStringSlicesEqual(t *testing.T, testLabel string, fixtureGot, fixtureWant []string) {
	t.Helper()
	if len(fixtureGot) != len(fixtureWant) {
		t.Fatalf("%s: got %v want %v", testLabel, fixtureGot, fixtureWant)
	}
	for testIndex := range fixtureWant {
		if fixtureGot[testIndex] != fixtureWant[testIndex] {
			t.Fatalf("%s: got %v want %v", testLabel, fixtureGot, fixtureWant)
		}
	}
}

func concatPEM(testParts ...[]byte) []byte {
	var testOut []byte
	for _, testPart := range testParts {
		testOut = append(testOut, testPart...)
	}
	return testOut
}

// foreignCertPEM is a valid certificate with Paperboat's CN but a
// foreign organisation: parsed, never owned.
func foreignCertPEM(t *testing.T) []byte {
	t.Helper()
	testPublicKey, testPrivateKey, fixtureErr := ed25519.GenerateKey(rand.Reader)
	if fixtureErr != nil {
		t.Fatal(fixtureErr)
	}
	testTemplate := &x509.Certificate{
		SerialNumber:          big.NewInt(7),
		Subject:               pkix.Name{CommonName: "Paperboat Local Root CA", Organization: []string{"Foreign Desktop CA"}},
		NotBefore:             time.Now().Add(-time.Hour),
		NotAfter:              time.Now().Add(time.Hour),
		IsCA:                  true,
		BasicConstraintsValid: true,
		KeyUsage:              x509.KeyUsageCertSign,
	}
	testDer, fixtureErr := x509.CreateCertificate(rand.Reader, testTemplate, testTemplate, testPublicKey, testPrivateKey)
	if fixtureErr != nil {
		t.Fatal(fixtureErr)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: testDer})
}

func TestPurgeDarwinOrphanTrustFailures(t *testing.T) {
	testSentinel := errors.New("covR3mac04 sentinel trust failure")

	t.Run("successDeletesOnlyOwnedSorted", func(t *testing.T) {
		testState := t.TempDir()
		testFirst := createOwnedRootFixture(t, testState, "one.example.test")
		testSecond := createOwnedRootFixture(t, testState, "two.example.test")
		testRunner := &sequenceRunner{testInventories: [][]byte{
			concatPEM(testSecond.pem, foreignCertPEM(t), testFirst.pem),
			nil,
		}}
		if fixtureErr := purgeDarwinOrphanTrust(context.Background(), testRunner.testRun); fixtureErr != nil {
			t.Fatalf("orphan trust success: %v", fixtureErr)
		}
		if testRunner.findCalls != 2 {
			t.Fatalf("find calls = %d, want first scan plus confirmation scan", testRunner.findCalls)
		}
		testDeletes := testRunner.deleteCalls()
		fixtureWant := sortedFingerprints([]ownedRoot{testFirst, testSecond})
		if len(testDeletes) != len(fixtureWant) {
			t.Fatalf("delete calls = %v, want fingerprints %v", testDeletes, fixtureWant)
		}
		for testIndex, testCall := range testDeletes {
			if testCall.testName != "/usr/bin/security" {
				t.Fatalf("delete call name = %q, want /usr/bin/security", testCall.testName)
			}
			assertStringSlicesEqual(t, "delete args", testCall.testArgs,
				[]string{"delete-certificate", "-Z", fixtureWant[testIndex], darwinSystemKeychain})
		}
	})

	t.Run("foreignOnlySkipsSecondScan", func(t *testing.T) {
		testRunner := &sequenceRunner{testInventories: [][]byte{foreignCertPEM(t)}}
		if fixtureErr := purgeDarwinOrphanTrust(context.Background(), testRunner.testRun); fixtureErr != nil {
			t.Fatalf("foreign-only orphan trust: %v", fixtureErr)
		}
		if testRunner.findCalls != 1 {
			t.Fatalf("find calls = %d, want exactly 1 with no owned roots", testRunner.findCalls)
		}
		if testDeletes := testRunner.deleteCalls(); len(testDeletes) != 0 {
			t.Fatalf("foreign-only delete calls = %v, want none", testDeletes)
		}
	})

	t.Run("inspectFailure", func(t *testing.T) {
		testRunner := &sequenceRunner{findErrs: []error{testSentinel}}
		fixtureErr := purgeDarwinOrphanTrust(context.Background(), testRunner.testRun)
		if !errors.Is(fixtureErr, testSentinel) {
			t.Fatalf("inspect failure error = %v, want wrapped sentinel", fixtureErr)
		}
		if fixtureErr == nil || !strings.Contains(fixtureErr.Error(), "inspect orphaned machine guard trust") {
			t.Fatalf("inspect failure not labelled: %v", fixtureErr)
		}
		if testDeletes := testRunner.deleteCalls(); len(testDeletes) != 0 {
			t.Fatalf("inspect failure delete calls = %v, want none", testDeletes)
		}
	})

	t.Run("deleteFailure", func(t *testing.T) {
		testState := t.TempDir()
		testOwned := createOwnedRootFixture(t, testState, "one.example.test")
		testRunner := &sequenceRunner{
			testInventories: [][]byte{testOwned.pem},
			deleteErr:       testSentinel,
		}
		fixtureErr := purgeDarwinOrphanTrust(context.Background(), testRunner.testRun)
		if !errors.Is(fixtureErr, testSentinel) {
			t.Fatalf("delete failure error = %v, want wrapped sentinel", fixtureErr)
		}
		if fixtureErr == nil || !strings.Contains(fixtureErr.Error(), "remove orphaned machine guard trust") {
			t.Fatalf("delete failure not labelled: %v", fixtureErr)
		}
		testDeletes := testRunner.deleteCalls()
		if len(testDeletes) != 1 {
			t.Fatalf("delete calls = %v, want exactly the one owned fingerprint", testDeletes)
		}
		assertStringSlicesEqual(t, "delete args", testDeletes[0].testArgs,
			[]string{"delete-certificate", "-Z", fingerprintOfDER(testOwned.certificate.Raw), darwinSystemKeychain})
		if testRunner.findCalls != 1 {
			t.Fatalf("find calls = %d, want 1 before the delete abort", testRunner.findCalls)
		}
	})

	t.Run("rootsRemainAfterDelete", func(t *testing.T) {
		testState := t.TempDir()
		testOwned := createOwnedRootFixture(t, testState, "one.example.test")
		testRunner := &sequenceRunner{testInventories: [][]byte{testOwned.pem, testOwned.pem}}
		fixtureErr := purgeDarwinOrphanTrust(context.Background(), testRunner.testRun)
		if fixtureErr == nil || !strings.Contains(fixtureErr.Error(), "owned machine guard root certificates remain in the System keychain") {
			t.Fatalf("remain-after-delete error = %v, want remain refusal", fixtureErr)
		}
		if testDeletes := testRunner.deleteCalls(); len(testDeletes) != 1 {
			t.Fatalf("delete calls = %v, want 1 before the confirmation scan", testDeletes)
		}
		if testRunner.findCalls != 2 {
			t.Fatalf("find calls = %d, want 2", testRunner.findCalls)
		}
	})

	t.Run("secondScanFailure", func(t *testing.T) {
		testState := t.TempDir()
		testOwned := createOwnedRootFixture(t, testState, "one.example.test")
		testRunner := &sequenceRunner{
			testInventories: [][]byte{testOwned.pem},
			findErrs:        []error{nil, testSentinel},
		}
		fixtureErr := purgeDarwinOrphanTrust(context.Background(), testRunner.testRun)
		if !errors.Is(fixtureErr, testSentinel) {
			t.Fatalf("second-scan error = %v, want sentinel", fixtureErr)
		}
		if fixtureErr != nil && strings.Contains(fixtureErr.Error(), "inspect orphaned machine guard trust") {
			t.Fatalf("second-scan error mislabelled as inspection: %v", fixtureErr)
		}
		if testDeletes := testRunner.deleteCalls(); len(testDeletes) != 1 {
			t.Fatalf("delete calls = %v, want 1 before the confirmation scan", testDeletes)
		}
	})

	t.Run("contextCanceledInLoop", func(t *testing.T) {
		testState := t.TempDir()
		testOwned := createOwnedRootFixture(t, testState, "one.example.test")
		fixtureCtx, fixtureCancel := context.WithCancel(context.Background())
		testRunner := &sequenceRunner{
			testInventories: [][]byte{testOwned.pem},
			onFind:          func(int) { fixtureCancel() },
		}
		fixtureErr := purgeDarwinOrphanTrust(fixtureCtx, testRunner.testRun)
		if !errors.Is(fixtureErr, context.Canceled) {
			t.Fatalf("cancel-in-loop error = %v, want context.Canceled", fixtureErr)
		}
		if testDeletes := testRunner.deleteCalls(); len(testDeletes) != 0 {
			t.Fatalf("cancel-in-loop delete calls = %v, want none after cancellation", testDeletes)
		}
		if testRunner.findCalls != 1 {
			t.Fatalf("find calls = %d, want 1", testRunner.findCalls)
		}
	})
}

func TestDarwinOwnedKeychainRootsParsing(t *testing.T) {
	testSentinel := errors.New("covR3mac04 sentinel runner failure")

	t.Run("dedupSortAndForeignFiltered", func(t *testing.T) {
		testState := t.TempDir()
		testFirst := createOwnedRootFixture(t, testState, "one.example.test")
		testSecond := createOwnedRootFixture(t, testState, "two.example.test")
		testInventory := concatPEM(testSecond.pem, foreignCertPEM(t), testFirst.pem, testFirst.pem)
		testRunner := &sequenceRunner{testInventories: [][]byte{testInventory}}
		fixtureGot, fixtureErr := darwinOwnedKeychainRoots(context.Background(), testRunner.testRun)
		if fixtureErr != nil {
			t.Fatalf("owned roots parsing: %v", fixtureErr)
		}
		assertStringSlicesEqual(t, "owned fingerprints",
			fixtureGot, sortedFingerprints([]ownedRoot{testFirst, testSecond}))
		if testRunner.findCalls != 1 || len(testRunner.testCalls) != 1 {
			t.Fatalf("runner calls = %v, want exactly one find-certificate", testRunner.testCalls)
		}
		if testRunner.testCalls[0].testName != "/usr/bin/security" {
			t.Fatalf("find call name = %q, want /usr/bin/security", testRunner.testCalls[0].testName)
		}
		assertStringSlicesEqual(t, "find args", testRunner.testCalls[0].testArgs,
			[]string{"find-certificate", "-a", "-p", "-c", "Paperboat Local Root CA", darwinSystemKeychain})
	})

	t.Run("emptyInventory", func(t *testing.T) {
		testRunner := &sequenceRunner{testInventories: [][]byte{nil}}
		fixtureGot, fixtureErr := darwinOwnedKeychainRoots(context.Background(), testRunner.testRun)
		if fixtureErr != nil || len(fixtureGot) != 0 {
			t.Fatalf("empty inventory got=%v err=%v, want empty and nil", fixtureGot, fixtureErr)
		}
	})

	t.Run("canceledContext", func(t *testing.T) {
		testRunner := &sequenceRunner{}
		fixtureCtx, fixtureCancel := context.WithCancel(context.Background())
		fixtureCancel()
		fixtureGot, fixtureErr := darwinOwnedKeychainRoots(fixtureCtx, testRunner.testRun)
		if !errors.Is(fixtureErr, context.Canceled) || fixtureGot != nil {
			t.Fatalf("canceled roots got=%v err=%v, want nil and context.Canceled", fixtureGot, fixtureErr)
		}
		if len(testRunner.testCalls) != 0 {
			t.Fatalf("canceled roots runner calls = %v, want none", testRunner.testCalls)
		}
	})

	t.Run("runnerError", func(t *testing.T) {
		testRunner := &sequenceRunner{findErrs: []error{testSentinel}}
		fixtureGot, fixtureErr := darwinOwnedKeychainRoots(context.Background(), testRunner.testRun)
		if !errors.Is(fixtureErr, testSentinel) || fixtureGot != nil {
			t.Fatalf("runner error got=%v err=%v, want nil and sentinel", fixtureGot, fixtureErr)
		}
	})

	t.Run("oversizeInventory", func(t *testing.T) {
		testRunner := &sequenceRunner{testInventories: [][]byte{bytes.Repeat([]byte("A"), (4<<20)+1)}}
		fixtureGot, fixtureErr := darwinOwnedKeychainRoots(context.Background(), testRunner.testRun)
		if fixtureGot != nil || fixtureErr == nil || fixtureErr.Error() != "machine guard root certificate inventory exceeds its bound" {
			t.Fatalf("oversize inventory got=%v err=%v, want bound refusal", fixtureGot, fixtureErr)
		}
	})

	t.Run("invalidInventoryGarbage", func(t *testing.T) {
		testRunner := &sequenceRunner{testInventories: [][]byte{[]byte("not pem at all\n")}}
		fixtureGot, fixtureErr := darwinOwnedKeychainRoots(context.Background(), testRunner.testRun)
		if fixtureGot != nil || fixtureErr == nil || fixtureErr.Error() != "invalid System keychain certificate inventory" {
			t.Fatalf("garbage inventory got=%v err=%v, want invalid-inventory refusal", fixtureGot, fixtureErr)
		}
	})

	t.Run("invalidInventoryNonCertificateBlock", func(t *testing.T) {
		testInventory := pem.EncodeToMemory(&pem.Block{Type: "PRIVATE KEY", Bytes: []byte{1, 2, 3}})
		testRunner := &sequenceRunner{testInventories: [][]byte{testInventory}}
		fixtureGot, fixtureErr := darwinOwnedKeychainRoots(context.Background(), testRunner.testRun)
		if fixtureGot != nil || fixtureErr == nil || fixtureErr.Error() != "invalid System keychain certificate inventory" {
			t.Fatalf("non-certificate inventory got=%v err=%v, want invalid-inventory refusal", fixtureGot, fixtureErr)
		}
	})

	t.Run("invalidInventoryOversizeBlock", func(t *testing.T) {
		testInventory := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: make([]byte, (32<<10)+1)})
		testRunner := &sequenceRunner{testInventories: [][]byte{testInventory}}
		fixtureGot, fixtureErr := darwinOwnedKeychainRoots(context.Background(), testRunner.testRun)
		if fixtureGot != nil || fixtureErr == nil || fixtureErr.Error() != "invalid System keychain certificate inventory" {
			t.Fatalf("oversize-block inventory got=%v err=%v, want invalid-inventory refusal", fixtureGot, fixtureErr)
		}
	})

	t.Run("unparseableCertificate", func(t *testing.T) {
		testInventory := pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: []byte("not a der certificate")})
		testRunner := &sequenceRunner{testInventories: [][]byte{testInventory}}
		fixtureGot, fixtureErr := darwinOwnedKeychainRoots(context.Background(), testRunner.testRun)
		if fixtureGot != nil || fixtureErr == nil || fixtureErr.Error() != "invalid System keychain certificate" {
			t.Fatalf("unparseable certificate got=%v err=%v, want invalid-certificate refusal", fixtureGot, fixtureErr)
		}
	})

	t.Run("tooManyOwnedRoots", func(t *testing.T) {
		testState := t.TempDir()
		var testInventory []byte
		for testIndex := 0; testIndex < 129; testIndex++ {
			testOwned := createOwnedRootFixture(t, testState, fmt.Sprintf("root%d.example.test", testIndex))
			testInventory = append(testInventory, testOwned.pem...)
		}
		testRunner := &sequenceRunner{testInventories: [][]byte{testInventory}}
		fixtureGot, fixtureErr := darwinOwnedKeychainRoots(context.Background(), testRunner.testRun)
		if fixtureGot != nil || fixtureErr == nil || fixtureErr.Error() != "machine guard root certificate inventory exceeds its bound" {
			t.Fatalf("129 roots got=%v err=%v, want bound refusal", fixtureGot, fixtureErr)
		}
	})
}
