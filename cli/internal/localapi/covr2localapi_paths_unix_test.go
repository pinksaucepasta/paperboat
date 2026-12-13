//go:build darwin || linux

package localapi

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// A login user's DNS file lives in the daemon state directory under the
// statedir runtime layout (not the run directory), and asking for its path
// creates nothing.
func TestCovR2LocalapiDNSFileUsesTheDaemonStateDir(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("checks a login user's resolution")
	}
	dir := localAPITestDir(t)
	base := filepath.Join(dir, "state")
	t.Cleanup(statedir.SetBaseForTest(base, filepath.Join(dir, "run")))
	t.Setenv(helperRuntimeRootEnv, "")
	want := filepath.Join(base, "user", "runtime", "daemon", "dns.json")
	if got := DNSFile(); got != want {
		t.Fatalf("DNSFile()=%q, want %q", got, want)
	}
	if _, err := os.Lstat(base); !os.IsNotExist(err) {
		t.Fatalf("DNSFile created state at %s (err=%v)", base, err)
	}
}

// A root process has no DNS file: it must not leave a root-owned file in the
// login user's state.
func TestCovR2LocalapiRootDNSFileIsEmptyForARootProcess(t *testing.T) {
	if os.Geteuid() != 0 {
		t.Skip("needs root: a root process must not leave a root-owned dns.json in the login user's state")
	}
	if got := DNSFile(); got != "" {
		t.Fatalf("root DNSFile()=%q, want empty", got)
	}
}
