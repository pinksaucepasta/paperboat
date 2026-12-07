//go:build windows

package service

import (
	"encoding/json"
	"strings"
	"testing"
)

func TestWindowsSessionOwnerDeclarationBindsGeneration(t *testing.T) {
	instance := "system"
	generation := strings.Repeat("a", 32)
	name, err := WindowsSessionOwnerName(generation)
	if err != nil {
		t.Fatal(err)
	}
	args := []string{"daemon", "__runtime-session-owner", "--generation", generation, "--instance", instance}
	cfg := Config{Platform: "windows", Kind: SessionOwnerKind, Instance: instance, Generation: generation, Executable: `C:\Program Files\Paperboat\releases\versions\2026.10.12.1\pb.exe`, User: "Paperboat", Arguments: args}
	body, err := renderWindowsService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var definition windowsServiceDefinition
	if err = json.Unmarshal(body, &definition); err != nil {
		t.Fatal(err)
	}
	if definition.Name != name || windowsServiceInstanceFromName(name) != instance || !windowsServiceUsesSID(name) || !windowsServiceArgumentsMatch(name, definition.Arguments) {
		t.Fatal("generation lost account identity, enrolled launcher, or command binding")
	}
	bad := append([]string(nil), args...)
	bad[3] = strings.Repeat("b", 32)
	if windowsServiceArgumentsMatch(name, bad) {
		t.Fatal("mismatched generation admitted")
	}
	if windowsServiceBaseNameFromName("PaperboatSessionOwner-"+instance+"-"+strings.Repeat("x", 32)) != "" {
		t.Fatal("invalid generation service admitted")
	}
}

// The updater, hostd and carrier verify their own service by (kind, generation); the name that resolves to is the
// one the installer declares, and a fixed-name role takes no generation.
func TestWindowsRoleNameMatchesTheDeclaredService(t *testing.T) {
	generation := strings.Repeat("a", 32)
	for kind, want := range map[string]string{
		HostdKind:        "PaperboatHostd-" + generation,
		CarrierKind:      "PaperboatCarrier-" + generation,
		SessionOwnerKind: "PaperboatSessionOwner-system-" + generation,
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
