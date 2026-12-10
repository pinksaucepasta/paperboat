//go:build windows

package service

import (
	"strings"
	"testing"
)

// The updater, hostd and carrier verify their own service by (kind, generation); the name that resolves to is the
// one the installer declares, and a fixed-name role takes no generation.
func TestWindowsRoleNameMatchesTheDeclaredService(t *testing.T) {
	generation := strings.Repeat("a", 32)
	for kind, want := range map[string]string{
		HostdKind:   "PaperboatHostd-" + generation,
		CarrierKind: "PaperboatCarrier-" + generation,
	} {
		name, err := windowsRoleName(kind, generation)
		if err != nil || name != want || name != windowsConfiguredServiceName(Config{Kind: kind, Instance: "system", Generation: generation}) {
			t.Fatalf("%s: name %q err %v", kind, name, err)
		}
		if _, err := windowsRoleName(kind, ""); err == nil {
			t.Fatalf("%s named without a generation", kind)
		}
	}
	if name, err := windowsRoleName(UpdaterKind, ""); err != nil || name != WindowsUpdaterName {
		t.Fatalf("updater %q err %v", name, err)
	}
	if _, err := windowsRoleName(UpdaterKind, generation); err == nil {
		t.Fatal("the updater took a generation")
	}
}
