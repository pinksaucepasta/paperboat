//go:build linux || darwin || windows

package machineguard

import (
	"errors"
	"os"
	"runtime"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

// testBrowserDomain is the local access domain the tests configure.
const testBrowserDomain = "local.example.test"

// testStateDir is a guard state directory whose installation recorded testBrowserDomain.
func testStateDir(t *testing.T) string {
	t.Helper()
	state := t.TempDir()
	recordTestDefaultDomain(t, state)
	return state
}

func allowUnprivilegedDomainRecord(t *testing.T) {
	t.Helper()
	previous := validateBrowserDomainsFile
	validateBrowserDomainsFile = func(string, string, os.FileInfo) error { return nil }
	t.Cleanup(func() { validateBrowserDomainsFile = previous })
}

// recordTestDefaultDomain records testBrowserDomain as the installed default in state.
func recordTestDefaultDomain(t *testing.T, state string) {
	t.Helper()
	if os.Geteuid() != 0 {
		allowUnprivilegedDomainRecord(t)
	}
	if err := os.MkdirAll(state, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := recordDefaultBrowserDomain(state, testBrowserDomain); err != nil {
		t.Fatal(err, ": ", errors.Unwrap(err))
	}
}

// localRootPEM is a new root as the guard makes it.
func localRootPEM(t *testing.T) []byte {
	t.Helper()
	ca, err := splitdns.LoadOrCreateRoot(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return ca.CertPEM()
}

// testOwners are two OS users as the platform's control connection names them.
func testOwners() (string, string) {
	if runtime.GOOS == "windows" {
		return "S-1-5-21-1-2-3-1000", "S-1-5-21-1-2-3-1001"
	}
	return "1000", "1001"
}
