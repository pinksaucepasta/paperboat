//go:build windows

package service

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
)

// covR3win08SwapWindowsServiceProbe replaces the SCM probe seam for one test
// and restores the real probe when the test (not parallel) finishes.
func covR3win08SwapWindowsServiceProbe(t *testing.T, probe func(string) (bool, error)) {
	t.Helper()
	original := windowsServiceProbe
	windowsServiceProbe = probe
	t.Cleanup(func() { windowsServiceProbe = original })
}

// TestCovR3Win08WindowsControllerRemoveMissingDeclaration pins the
// fail-closed orphan scan at the top of Remove: with the declaration file
// gone, a still-registered service is ErrInvalidDefinition +
// ErrUndeclaredService (never silently dropped), an absent service is a
// no-op, a probe failure propagates verbatim, and a name that cannot be a
// Paperboat service is refused before the probe is consulted at all.
func TestCovR3Win08WindowsControllerRemoveMissingDeclaration(t *testing.T) {
	covR3win08ProbeErr := errors.New("covr3win08 probe failure")
	for _, tc := range []struct {
		name           string
		file           string
		exists         bool
		probeErr       error
		wantCalls      int
		wantName       string
		wantInvalid    bool
		wantUndeclared bool
		wantProbeErr   bool
		wantNil        bool
	}{
		{
			name:           "registered service without declaration is refused",
			file:           "PaperboatUpdated.json",
			exists:         true,
			wantCalls:      1,
			wantName:       "PaperboatUpdated",
			wantInvalid:    true,
			wantUndeclared: true,
		},
		{
			name:      "absent service without declaration is a no-op",
			file:      "PaperboatUpdated.json",
			exists:    false,
			wantCalls: 1,
			wantName:  "PaperboatUpdated",
			wantNil:   true,
		},
		{
			name:         "probe failure propagates",
			file:         "PaperboatUpdated.json",
			probeErr:     covR3win08ProbeErr,
			wantCalls:    1,
			wantName:     "PaperboatUpdated",
			wantProbeErr: true,
		},
		{
			name:        "foreign missing declaration name is refused before probing",
			file:        "Foreign.json",
			exists:      true,
			wantCalls:   0,
			wantInvalid: true,
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			calls := 0
			probedName := ""
			covR3win08SwapWindowsServiceProbe(t, func(name string) (bool, error) {
				calls++
				probedName = name
				return tc.exists, tc.probeErr
			})
			path := filepath.Join(t.TempDir(), tc.file)
			err := (WindowsController{}).Remove(context.Background(), path)
			switch {
			case tc.wantNil:
				if err != nil {
					t.Errorf("Remove(missing declaration, absent service)=%v, want nil", err)
				}
			case tc.wantProbeErr:
				if !errors.Is(err, covR3win08ProbeErr) || errors.Is(err, ErrInvalidDefinition) || errors.Is(err, ErrUndeclaredService) {
					t.Errorf("Remove(missing declaration, probe fails)=%v, want the probe error alone", err)
				}
			default:
				if tc.wantInvalid && !errors.Is(err, ErrInvalidDefinition) {
					t.Errorf("Remove(missing declaration)=%v, want ErrInvalidDefinition", err)
				}
				if tc.wantUndeclared && !errors.Is(err, ErrUndeclaredService) {
					t.Errorf("Remove(missing declaration, registered service)=%v, want ErrUndeclaredService", err)
				}
				if !tc.wantUndeclared && errors.Is(err, ErrUndeclaredService) {
					t.Errorf("Remove(missing declaration)=%v, must not claim ErrUndeclaredService", err)
				}
			}
			if calls != tc.wantCalls {
				t.Errorf("probe called %d times, want %d", calls, tc.wantCalls)
			}
			if tc.wantCalls > 0 && probedName != tc.wantName {
				t.Errorf("probe called with %q, want %q (name derived from the declaration path)", probedName, tc.wantName)
			}
		})
	}
}

// TestCovR3Win08WindowsControllerRemoveMalformedDeclaration pins the other
// side of the missing-declaration branch: a declaration that exists but is
// malformed is refused with ErrInvalidDefinition alone — the probe is never
// consulted (so a present-but-unparseable ownership proof is not downgraded
// to the orphan scan) and the file is left byte-unchanged for a later sweep.
func TestCovR3Win08WindowsControllerRemoveMalformedDeclaration(t *testing.T) {
	calls := 0
	covR3win08SwapWindowsServiceProbe(t, func(string) (bool, error) {
		calls++
		return true, nil
	})
	path := filepath.Join(t.TempDir(), "PaperboatUpdated.json")
	malformed := []byte("{}")
	if err := os.WriteFile(path, malformed, 0o600); err != nil {
		t.Fatal(err)
	}
	err := (WindowsController{}).Remove(context.Background(), path)
	if !errors.Is(err, ErrInvalidDefinition) || errors.Is(err, ErrUndeclaredService) || errors.Is(err, os.ErrNotExist) {
		t.Errorf("Remove(malformed declaration)=%v, want ErrInvalidDefinition alone (no ErrUndeclaredService, no ErrNotExist)", err)
	}
	if calls != 0 {
		t.Errorf("probe called %d times for a malformed declaration, want 0", calls)
	}
	retained, readErr := os.ReadFile(path)
	if readErr != nil || string(retained) != string(malformed) {
		t.Errorf("refused declaration must remain byte-unchanged: bytes=%q error=%v", retained, readErr)
	}
}
