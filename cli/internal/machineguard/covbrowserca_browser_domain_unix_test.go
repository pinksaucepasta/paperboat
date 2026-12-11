//go:build linux || darwin

package machineguard

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
)

// covBrowserCAReadSelection snapshots a selection file: data, exists, known.
// known is false when the file could not be read at all (e.g. permission),
// in which case unchanged-assertions are skipped rather than guessed.
func covBrowserCAReadSelection(path string) ([]byte, bool, bool) {
	data, err := os.ReadFile(path)
	if err == nil {
		return data, true, true
	}
	if os.IsNotExist(err) {
		return nil, false, true
	}
	return nil, false, false
}

func covBrowserCAAssertSelectionUnchanged(t *testing.T, path string, before []byte, existed, known bool) {
	t.Helper()
	if !known {
		return
	}
	after, exists, knownAfter := covBrowserCAReadSelection(path)
	if !knownAfter || exists != existed || !bytes.Equal(after, before) {
		t.Fatalf("selection file %s changed: existed %v -> %v", path, existed, exists)
	}
}

// covBrowserCASeedOwners writes a selection record with count owners all
// selecting domain, and returns the file bytes.
func covBrowserCASeedOwners(t *testing.T, state string, count int, domain string) []byte {
	t.Helper()
	owners := make(map[string]string, count)
	for i := 0; i < count; i++ {
		owners[strconv.Itoa(1000+i)] = domain
	}
	domains := browserDomains{Schema: browserDomainSchema, Default: testBrowserDomain, Owners: owners}
	if err := writeBrowserDomains(state, domains); err != nil {
		t.Fatal(err)
	}
	data, err := os.ReadFile(filepath.Join(state, "browser-domains.json"))
	if err != nil {
		t.Fatal(err)
	}
	return data
}

func covBrowserCAInvokingUID() int {
	uid, ok := InvokingUID()
	if !ok {
		uid = os.Getuid()
	}
	return uid
}

// InstallBrowserDomain must refuse non-privileged, foreign-owner and
// invalid-domain calls before locking or touching any selection state.
func TestCovBrowserCAInstallBrowserDomainRefusesBeforeTouchingState(t *testing.T) {
	selectionPath := filepath.Join(DefaultStateDir, "browser-domains.json")

	t.Run("non-root privilege refusal", func(t *testing.T) {
		if os.Geteuid() == 0 {
			t.Skip("non-root refusal requires a non-root invoking user")
		}
		before, existed, known := covBrowserCAReadSelection(selectionPath)
		_, err := InstallBrowserDomain(t.Context(), "", strconv.Itoa(covBrowserCAInvokingUID()), "valid.example.test")
		if err == nil || !strings.Contains(err.Error(), "machine guard must run as root") {
			t.Fatalf("non-root install: %v", err)
		}
		covBrowserCAAssertSelectionUnchanged(t, selectionPath, before, existed, known)
	})

	t.Run("root caller and domain refusals", func(t *testing.T) {
		if os.Geteuid() != 0 {
			t.Skip("caller and domain refusals require root; OS trust boundary is not reached")
		}
		invoking := covBrowserCAInvokingUID()
		for _, tc := range []struct {
			name   string
			owner  string
			domain string
			want   string
		}{
			{"foreign owner", strconv.Itoa(invoking + 1), "valid.example.test", "does not match the invoking OS user"},
			{"malformed owner", "foreign", "valid.example.test", "invalid browser domain owner UID"},
			{"public suffix domain", strconv.Itoa(invoking), "co.uk", "cannot be a public suffix"},
		} {
			t.Run(tc.name, func(t *testing.T) {
				before, existed, known := covBrowserCAReadSelection(selectionPath)
				if _, err := InstallBrowserDomain(t.Context(), "", tc.owner, tc.domain); err == nil || !strings.Contains(err.Error(), tc.want) {
					t.Fatalf("install owner=%q domain=%q: %v", tc.owner, tc.domain, err)
				}
				covBrowserCAAssertSelectionUnchanged(t, selectionPath, before, existed, known)
			})
		}
	})
}

// A failed trust install for the already-approved default domain must not
// retire the shared trust or its CA state: cleanupNew returns at once.
func TestCovBrowserCAApplyApprovedDomainFailurePreservesSharedTrust(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("protected-state lifecycle requires root; OS trust boundary is injected")
	}
	state := testStateDir(t)
	cfg := Config{StateDir: state}
	selectionPath := filepath.Join(state, "browser-domains.json")

	removeCalls := 0
	removeFake := func(context.Context, Config, []byte) error {
		removeCalls++
		return nil
	}
	installOK := func(context.Context, Config, []byte) error { return nil }
	if _, err := applyBrowserDomainTrust(t.Context(), cfg, "1000", "mynet.xyz", installOK, removeFake); err != nil {
		t.Fatal(err)
	}
	if _, err := prepareNamespaceCA(state, testBrowserDomain, false); err != nil {
		t.Fatal(err)
	}
	pemPath := filepath.Join(state, "certificates", testBrowserDomain, "rootCA.pem")
	beforePEM, err := os.ReadFile(pemPath)
	if err != nil {
		t.Fatal(err)
	}
	beforeSelection, err := os.ReadFile(selectionPath)
	if err != nil {
		t.Fatal(err)
	}

	installFail := errors.New("trust install unavailable")
	installCalls := 0
	_, err = applyBrowserDomainTrust(t.Context(), cfg, "1000", testBrowserDomain, func(context.Context, Config, []byte) error {
		installCalls++
		return installFail
	}, removeFake)
	if !errors.Is(err, installFail) {
		t.Fatalf("approved-domain install failure: %v", err)
	}
	if installCalls != 1 {
		t.Fatalf("installTrust calls = %d, want 1", installCalls)
	}
	if removeCalls != 0 {
		t.Fatalf("removeTrust called %d times for the already-approved domain", removeCalls)
	}
	afterPEM, err := os.ReadFile(pemPath)
	if err != nil {
		t.Fatalf("default CA state removed: %v", err)
	}
	if !bytes.Equal(afterPEM, beforePEM) {
		t.Fatal("default CA certificate changed after failed install")
	}
	afterSelection, err := os.ReadFile(selectionPath)
	if err != nil || !bytes.Equal(afterSelection, beforeSelection) {
		t.Fatalf("selection changed after failed install: %v", err)
	}
	if domain, err := selectedBrowserDomain(state, "1000"); err != nil || domain != "mynet.xyz" {
		t.Fatalf("selection after failed install = %q, %v", domain, err)
	}
}

// At 512 recorded owners a new owner is refused before any CA is prepared
// or trust is installed.
func TestCovBrowserCAApplyOwnerCapacityRefused(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("protected-state lifecycle requires root; OS trust boundary is injected")
	}
	state := testStateDir(t)
	cfg := Config{StateDir: state}
	before := covBrowserCASeedOwners(t, state, 512, "cap.example.test")

	installCalls := 0
	_, err := applyBrowserDomainTrust(t.Context(), cfg, "2000", "overflow.example.test", func(context.Context, Config, []byte) error {
		installCalls++
		return nil
	}, func(context.Context, Config, []byte) error { return nil })
	if err == nil || !strings.Contains(err.Error(), "browser domain owner capacity reached") {
		t.Fatalf("capacity refusal: %v", err)
	}
	if installCalls != 0 {
		t.Fatalf("installTrust called %d times at capacity", installCalls)
	}
	if _, err := os.Lstat(filepath.Join(state, "certificates", "overflow.example.test")); !os.IsNotExist(err) {
		t.Fatalf("CA state prepared at capacity: %v", err)
	}
	after, err := os.ReadFile(filepath.Join(state, "browser-domains.json"))
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("selection changed at capacity: %v", err)
	}
}

// A selection growing past 64 KiB is refused after install, and the cleanup
// removes the newly created trust and CA state, leaving the record intact.
// 511 owners with 118-char domains marshal to 65491 bytes; the new owner
// pushes the record over the limit.
func TestCovBrowserCAApplyOversizeSelectionRefused(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("protected-state lifecycle requires root; OS trust boundary is injected")
	}
	state := testStateDir(t)
	cfg := Config{StateDir: state}
	seedDomain := strings.Repeat("a", 63) + "." + strings.Repeat("a", 41) + ".example.test"
	newDomain := strings.Repeat("b", 63) + "." + strings.Repeat("b", 41) + ".example.test"
	before := covBrowserCASeedOwners(t, state, 511, seedDomain)
	if len(before) > 64<<10 {
		t.Fatalf("seed selection is oversize itself: %d bytes", len(before))
	}
	domains, err := loadBrowserDomains(state)
	if err != nil {
		t.Fatal(err)
	}
	domains.Owners["2000"] = newDomain
	data, err := json.Marshal(domains)
	if err != nil {
		t.Fatal(err)
	}
	if len(data) <= 64<<10 {
		t.Fatalf("seed does not cross the oversize branch: %d bytes", len(data))
	}

	installCalls := 0
	removeCalls := 0
	_, err = applyBrowserDomainTrust(t.Context(), cfg, "2000", newDomain, func(context.Context, Config, []byte) error {
		installCalls++
		return nil
	}, func(context.Context, Config, []byte) error {
		removeCalls++
		return nil
	})
	if err == nil || !strings.Contains(err.Error(), "protected browser domain selection capacity reached") {
		t.Fatalf("oversize refusal: %v", err)
	}
	if installCalls != 1 {
		t.Fatalf("installTrust calls = %d, want 1 (size is checked after install)", installCalls)
	}
	if removeCalls != 1 {
		t.Fatalf("removeTrust calls = %d, want 1 (cleanup of the new domain)", removeCalls)
	}
	if _, err := os.Lstat(filepath.Join(state, "certificates", newDomain)); !os.IsNotExist(err) {
		t.Fatalf("oversize refusal leaked CA state: %v", err)
	}
	after, err := os.ReadFile(filepath.Join(state, "browser-domains.json"))
	if err != nil || !bytes.Equal(after, before) {
		t.Fatalf("selection changed after oversize refusal: %v", err)
	}
}
