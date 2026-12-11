//go:build windows

package daemoncmd

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

var covR3win03AdminErr = errors.New("covr3win03 admin call failed")

// installed() is whether root/install.json can be stat'ed in the pointed state dir.
func TestCovR3Win03InstalledHostdTargetInstalledFlagOnWindows(t *testing.T) {
	base := t.TempDir()
	restore := statedir.SetBaseForTest(base, t.TempDir())
	t.Cleanup(restore)
	target, err := installedHostdTarget()
	if err != nil {
		t.Fatal(err)
	}
	if target.installed() {
		t.Fatal("no install.json: installed() = true, want false")
	}
	root := filepath.Join(base, "root")
	if err := os.MkdirAll(root, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(statedir.InstallFile(), []byte("{}\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if !target.installed() {
		t.Fatal("install.json present: installed() = false, want true")
	}
	if err := os.Remove(statedir.InstallFile()); err != nil {
		t.Fatal(err)
	}
	if target.installed() {
		t.Fatal("install.json removed: installed() = true, want false")
	}
}

// An install path that cannot be stat'ed at all (root/ is a regular file, so the stat fails
// with a not-a-directory error) counts as not installed, not as installed.
func TestCovR3Win03InstalledHostdTargetUnstatableInstallFileOnWindows(t *testing.T) {
	base := t.TempDir()
	restore := statedir.SetBaseForTest(base, t.TempDir())
	t.Cleanup(restore)
	if err := os.WriteFile(filepath.Join(base, "root"), []byte("x"), 0o600); err != nil {
		t.Fatal(err)
	}
	target, err := installedHostdTarget()
	if err != nil {
		t.Fatal(err)
	}
	if target.installed() {
		t.Fatal("unstatable install file: installed() = true, want false")
	}
}

// dial asks paperboatd once (OpStatus): a failed call propagates, a stopped host child is
// "not running". ask then answers only from that same call: not ready until HostReady, then
// the version it carried.
func TestCovR3Win03InstalledHostdTargetDialAndAskOnWindows(t *testing.T) {
	previous := adminCall
	t.Cleanup(func() { adminCall = previous })
	var status adminapi.Status
	var callErr error
	var ops []adminapi.Op
	adminCall = func(_ context.Context, request adminapi.Request) (adminapi.Response, error) {
		ops = append(ops, request.Op)
		if callErr != nil {
			return adminapi.Response{}, callErr
		}
		result, err := json.Marshal(status)
		if err != nil {
			return adminapi.Response{}, err
		}
		return adminapi.Response{OK: true, Result: result}, nil
	}
	for _, test := range []struct {
		name       string
		status     adminapi.Status
		callErr    error
		wantDial   string // substring of the dial error; "" means dial succeeds
		wantVers   string
		wantAskErr string // substring of the ask error; "" means ask succeeds
	}{
		{"admin call fails", adminapi.Status{}, covR3win03AdminErr, "covr3win03 admin call failed", "", "not ready"},
		{"host child stopped", adminapi.Status{Version: "v9"}, nil, "not running", "", "not ready"},
		{"host child not ready", adminapi.Status{Version: "v9", HostRunning: true}, nil, "", "", "not ready"},
		{"host child ready", adminapi.Status{Version: "2026.12.11.3", HostRunning: true, HostReady: true}, nil, "", "2026.12.11.3", ""},
	} {
		t.Run(test.name, func(t *testing.T) {
			status, callErr, ops = test.status, test.callErr, nil
			target, err := installedHostdTarget()
			if err != nil {
				t.Fatal(err)
			}
			dialErr := target.dial(t.Context())
			switch {
			case test.wantDial == "" && dialErr != nil:
				t.Fatalf("dial = %v, want nil", dialErr)
			case test.wantDial != "" && (dialErr == nil || !strings.Contains(dialErr.Error(), test.wantDial)):
				t.Fatalf("dial = %v, want an error containing %q", dialErr, test.wantDial)
			case test.callErr != nil && !errors.Is(dialErr, covR3win03AdminErr):
				t.Fatalf("dial = %v, want the admin call error propagated", dialErr)
			}
			version, askErr := target.ask(t.Context())
			if version != test.wantVers {
				t.Fatalf("ask version = %q, want %q (ask err %v)", version, test.wantVers, askErr)
			}
			if test.wantAskErr == "" && askErr != nil {
				t.Fatalf("ask = %v, want nil", askErr)
			}
			if test.wantAskErr != "" && (askErr == nil || !strings.Contains(askErr.Error(), test.wantAskErr)) {
				t.Fatalf("ask = %v, want an error containing %q", askErr, test.wantAskErr)
			}
			if len(ops) != 1 || ops[0] != adminapi.OpStatus {
				t.Fatalf("admin ops = %v, want exactly one OpStatus from dial", ops)
			}
		})
	}
}
