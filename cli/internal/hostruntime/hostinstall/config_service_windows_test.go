//go:build windows

package hostinstall

import (
	"errors"
	"strings"
	"testing"
)

func TestWindowsConfigServiceUsesProtectedOwner(t *testing.T) {
	owner := "S-1-5-21-1-2-3-1001"
	install := WindowsRuntimeConfig{OwnerSID: owner, Committed: true, MachineID: "machine", StateRoot: `C:\Users\owner\runtime`}
	definition, err := windowsConfigServiceDefinition(install, owner)
	if err != nil {
		t.Fatal(err)
	}
	if definition.Instance != "" || !strings.Contains(definition.ConfigRoot, WindowsProgramDataRoot()) {
		t.Fatalf("config service not bound to system layout: %+v", definition)
	}
	want := []string{"daemon", "__runtime-config"}
	if len(definition.Arguments) != len(want) {
		t.Fatalf("worker arguments = %v, want %v", definition.Arguments, want)
	}
	for i := range want {
		if definition.Arguments[i] != want[i] {
			t.Fatal("worker arguments lost role command")
		}
	}
	for _, change := range []func(*WindowsRuntimeConfig){
		func(v *WindowsRuntimeConfig) { v.OwnerSID = "S-1-5-21-1-2-3-1002" },
		func(v *WindowsRuntimeConfig) { v.Committed = false },
		func(v *WindowsRuntimeConfig) { v.MachineID = "" },
	} {
		candidate := install
		change(&candidate)
		if _, err := windowsConfigServiceDefinition(candidate, owner); !errors.Is(err, ErrInvalidRequest) {
			t.Fatalf("accepted different/uncommitted owner installation: %v", err)
		}
	}
}
