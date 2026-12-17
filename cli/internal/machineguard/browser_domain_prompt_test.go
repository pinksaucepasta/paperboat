//go:build linux || darwin || windows

package machineguard

import "testing"

// G-16 macOS (golden 2026-12-17): `pb config local-access domain set` exited 82 (trust pending) because its root step
// could never ask at the Mac's screen for the new domain's root. An explicit domain change may, as pb trust may.
func TestExplicitDomainChangeMayAskAtTheScreen(t *testing.T) {
	if cfg := browserDomainConfig(); !cfg.promptTrust || cfg.StateDir != DefaultStateDir {
		t.Fatalf("domain change config = %+v, want the machine state with promptTrust", cfg)
	}
}
