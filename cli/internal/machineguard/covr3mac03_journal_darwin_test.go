//go:build darwin

package machineguard

import (
	"encoding/json"
	"maps"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/splitdns"
)

// covR3mac03ResetDarwinPlatform swaps the package-global darwin platform state
// for the duration of one (sub)test and restores the previous fields on cleanup.
// The individual fields are saved rather than the whole struct, which embeds a
// mutex and must not be copied.
func covR3mac03ResetDarwinPlatform(t *testing.T, covR3mac03StateDir string, covR3mac03Aliases, covR3mac03Active map[string]bool) {
	t.Helper()
	darwinPlatform.Lock()
	covR3mac03OldCfg := darwinPlatform.cfg
	covR3mac03OldAliases := darwinPlatform.aliases
	covR3mac03OldActive := darwinPlatform.active
	covR3mac03OldRetiring := darwinPlatform.retiring
	darwinPlatform.cfg = Config{StateDir: covR3mac03StateDir}
	darwinPlatform.aliases = covR3mac03Aliases
	darwinPlatform.active = covR3mac03Active
	darwinPlatform.retiring = false
	darwinPlatform.Unlock()
	t.Cleanup(func() {
		darwinPlatform.Lock()
		defer darwinPlatform.Unlock()
		darwinPlatform.cfg = covR3mac03OldCfg
		darwinPlatform.aliases = covR3mac03OldAliases
		darwinPlatform.active = covR3mac03OldActive
		darwinPlatform.retiring = covR3mac03OldRetiring
	})
}

// TestCovR3Mac03DarwinLoadAliasesJournal pins the alias-journal reader:
// a missing journal starts empty, a valid journal (owned machine address,
// browser gateway, managed SSH source) loads verbatim, and foreign addresses,
// bad JSON and oversize journals are refused.
//
// Mutation: dropping the address validation at protection_darwin.go:50 makes
// the foreign-address case load instead of failing; ignoring the Unmarshal
// error at :46 makes the bad-JSON and oversize cases pass.
func TestCovR3Mac03DarwinLoadAliasesJournal(t *testing.T) {
	covR3mac03Valid, covR3mac03Err := json.Marshal(map[string]bool{
		"127.100.0.4":             true,
		splitdns.BrowserGatewayIP: true,
		"127.0.7.200":             true,
	})
	if covR3mac03Err != nil {
		t.Fatal(covR3mac03Err)
	}
	covR3mac03Cases := []struct {
		covR3mac03Name          string
		covR3mac03Journal       []byte
		covR3mac03Write         bool
		covR3mac03WantErr       string
		covR3mac03WantAddresses map[string]bool
	}{
		{
			covR3mac03Name:          "missing journal starts empty",
			covR3mac03Write:         false,
			covR3mac03WantAddresses: map[string]bool{},
		},
		{
			covR3mac03Name:    "valid journal loads verbatim",
			covR3mac03Journal: covR3mac03Valid,
			covR3mac03Write:   true,
			covR3mac03WantAddresses: map[string]bool{
				"127.100.0.4":             true,
				splitdns.BrowserGatewayIP: true,
				"127.0.7.200":             true,
			},
		},
		{
			covR3mac03Name:    "foreign address refused",
			covR3mac03Journal: []byte(`{"203.0.113.9":true}`),
			covR3mac03Write:   true,
			covR3mac03WantErr: "invalid protected alias journal address",
		},
		{
			covR3mac03Name:    "bad JSON refused",
			covR3mac03Journal: []byte(`{`),
			covR3mac03Write:   true,
			covR3mac03WantErr: "invalid Paperboat alias journal",
		},
		{
			covR3mac03Name:    "oversize journal refused",
			covR3mac03Journal: []byte(strings.Repeat("a", (1<<20)+1)),
			covR3mac03Write:   true,
			covR3mac03WantErr: "invalid Paperboat alias journal",
		},
	}
	for _, covR3mac03Case := range covR3mac03Cases {
		t.Run(covR3mac03Case.covR3mac03Name, func(t *testing.T) {
			covR3mac03Dir := t.TempDir()
			covR3mac03ResetDarwinPlatform(t, covR3mac03Dir, nil, nil)
			if covR3mac03Case.covR3mac03Write {
				if covR3mac03Err := os.WriteFile(filepath.Join(covR3mac03Dir, "aliases.json"), covR3mac03Case.covR3mac03Journal, 0o600); covR3mac03Err != nil {
					t.Fatal(covR3mac03Err)
				}
			}
			darwinPlatform.Lock()
			covR3mac03Err := darwinLoadAliases(Config{StateDir: covR3mac03Dir})
			darwinPlatform.Unlock()
			if covR3mac03Case.covR3mac03WantErr != "" {
				if covR3mac03Err == nil || !strings.Contains(covR3mac03Err.Error(), covR3mac03Case.covR3mac03WantErr) {
					t.Fatalf("load error = %v, want containing %q", covR3mac03Err, covR3mac03Case.covR3mac03WantErr)
				}
				return
			}
			if covR3mac03Err != nil {
				t.Fatalf("load valid journal: %v", covR3mac03Err)
			}
			if darwinPlatform.aliases == nil {
				t.Fatalf("successful load left a nil alias map, want non-nil (first journal assignment would panic)")
			}
			if !maps.Equal(darwinPlatform.aliases, covR3mac03Case.covR3mac03WantAddresses) {
				t.Fatalf("aliases = %v, want %v", darwinPlatform.aliases, covR3mac03Case.covR3mac03WantAddresses)
			}
			if darwinPlatform.cfg.StateDir != covR3mac03Dir {
				t.Fatalf("recorded StateDir = %q, want %q", darwinPlatform.cfg.StateDir, covR3mac03Dir)
			}
		})
	}
}

// TestCovR3Mac03DarwinSaveAliasesRoundTrip pins the journal writer: the bytes
// on disk decode to exactly the in-memory map with mode 0600, and a StateDir
// that does not exist fails without leaving a partial file.
//
// Mutation: writing with a looser mode at protection_darwin.go:61, or
// ignoring the darwinWrite error at :56-62, makes the mode / missing-dir
// assertions fail.
func TestCovR3Mac03DarwinSaveAliasesRoundTrip(t *testing.T) {
	covR3mac03Dir := t.TempDir()
	covR3mac03Want := map[string]bool{
		"127.100.0.4":             true,
		splitdns.BrowserGatewayIP: true,
		"127.0.7.200":             true,
	}
	covR3mac03ResetDarwinPlatform(t, covR3mac03Dir, covR3mac03Want, nil)
	darwinPlatform.Lock()
	covR3mac03Err := darwinSaveAliases()
	darwinPlatform.Unlock()
	if covR3mac03Err != nil {
		t.Fatalf("save aliases: %v", covR3mac03Err)
	}
	covR3mac03Path := filepath.Join(covR3mac03Dir, "aliases.json")
	covR3mac03Info, covR3mac03Err := os.Stat(covR3mac03Path)
	if covR3mac03Err != nil {
		t.Fatalf("saved journal missing: %v", covR3mac03Err)
	}
	if covR3mac03Info.Mode().Perm() != 0o600 {
		t.Fatalf("journal mode = %o, want 600", covR3mac03Info.Mode().Perm())
	}
	covR3mac03Data, covR3mac03Err := os.ReadFile(covR3mac03Path)
	if covR3mac03Err != nil {
		t.Fatal(covR3mac03Err)
	}
	var covR3mac03Got map[string]bool
	if covR3mac03Err := json.Unmarshal(covR3mac03Data, &covR3mac03Got); covR3mac03Err != nil {
		t.Fatalf("saved journal does not decode: %v (%s)", covR3mac03Err, covR3mac03Data)
	}
	if !maps.Equal(covR3mac03Got, covR3mac03Want) {
		t.Fatalf("saved journal = %v, want %v", covR3mac03Got, covR3mac03Want)
	}

	covR3mac03MissingDir := filepath.Join(covR3mac03Dir, "no-such-dir", "nested")
	covR3mac03ResetDarwinPlatform(t, covR3mac03MissingDir, map[string]bool{"127.100.0.4": true}, nil)
	darwinPlatform.Lock()
	covR3mac03Err = darwinSaveAliases()
	darwinPlatform.Unlock()
	if covR3mac03Err == nil {
		t.Fatalf("save into missing dir succeeded, want error")
	}
	if _, covR3mac03Err := os.Stat(filepath.Join(covR3mac03MissingDir, "aliases.json")); !os.IsNotExist(covR3mac03Err) {
		t.Fatalf("failed save left a partial journal or unexpected stat error: %v", covR3mac03Err)
	}
}
