//go:build darwin

package privateproxyconfig

import (
	"bytes"
	"os"
	"path/filepath"
	"testing"
)

// The real network settings of a CI Mac: the snapshot parses what networksetup prints, and as root the setting is made,
// seen by scutil as browsers see it, and undone by a new process.
func TestMacRealNetworkSettings(t *testing.T) {
	adapter := NewMacOSAdapter(ExecRunner{})
	before, err := adapter.Snapshot(t.Context())
	if err != nil {
		t.Fatalf("snapshot: %v", err)
	}
	if browser, err := BrowserProxy(t.Context()); err != nil || browser == "" {
		t.Fatalf("browser setting %q %v", browser, err)
	}
	if os.Getenv("GITHUB_ACTIONS") != "true" || os.Geteuid() != 0 {
		t.Skip("setting the proxy needs root on a CI machine")
	}
	if other, err := adapter.Other(before); err != nil || other {
		t.Fatalf("a CI Mac with another proxy: %v %v", other, err)
	}
	path := filepath.Join(t.TempDir(), "journal.json")
	manager, _ := New(path, adapter)
	if err := manager.Install(t.Context(), "http://127.0.0.1:17391/proxy-aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa.pac"); err != nil {
		t.Fatal(err)
	}
	browser, browserErr := BrowserProxy(t.Context())
	crashed, _ := New(path, NewMacOSAdapter(ExecRunner{})) // no Remove ran
	if err := crashed.Recover(t.Context()); err != nil {
		t.Fatal(err)
	}
	if browserErr != nil || browser != BrowserPaperboat {
		t.Fatalf("browser setting after install %q %v", browser, browserErr)
	}
	if after, err := adapter.Snapshot(t.Context()); err != nil || !bytes.Equal(after, before) {
		t.Fatalf("not as before, %v:\n%s\n%s", err, before, after)
	}
}
