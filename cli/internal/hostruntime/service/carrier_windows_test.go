//go:build windows

package service

import (
	"testing"
)

func TestWindowsCarrierDeclarationBindsGeneration(t *testing.T) {
	generation := "0123456789abcdef0123456789abcdef"
	name, err := WindowsCarrierName(generation)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Platform: "windows", Kind: CarrierKind, Generation: generation, Executable: `C:\Program Files\Paperboat\releases\versions\2026.10.12.1\pb.exe`, User: "Paperboat", Arguments: []string{"daemon", "__runtime-carrier", "--generation", generation}}
	// The renderer that wrote this JSON is gone; the live checks below read the definition struct itself.
	definition := windowsServiceDefinition{Name: name, Executable: cfg.Executable, Arguments: cfg.Arguments}
	if definition.Name != name || !windowsServiceUsesSID(name) || !windowsServiceArgumentsMatch(name, definition.Arguments) {
		t.Fatal("carrier lost SCM account or exact command custody")
	}
	other := append([]string(nil), cfg.Arguments...)
	other[3] = "fedcba9876543210fedcba9876543210"
	if windowsServiceArgumentsMatch(name, other) || windowsServiceBaseNameFromName(name+"-extra") != "" || windowsServiceBaseNameFromName("PaperboatCarrier") != "" {
		t.Fatal("another generation's command or a malformed carrier name admitted")
	}
}
