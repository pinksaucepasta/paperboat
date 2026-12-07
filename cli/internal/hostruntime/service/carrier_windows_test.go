//go:build windows

package service

import (
	"encoding/json"
	"errors"
	"testing"
)

func TestWindowsCarrierDeclarationBindsGeneration(t *testing.T) {
	generation := "0123456789abcdef0123456789abcdef"
	name, err := WindowsCarrierName(generation)
	if err != nil {
		t.Fatal(err)
	}
	cfg := Config{Platform: "windows", Kind: CarrierKind, Generation: generation, Executable: `C:\Program Files\Paperboat\releases\versions\2026.10.12.1\pb.exe`, User: "Paperboat", Arguments: []string{"daemon", "__runtime-carrier", "--generation", generation}}
	body, err := renderWindowsService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var definition windowsServiceDefinition
	if err := json.Unmarshal(body, &definition); err != nil {
		t.Fatal(err)
	}
	if definition.Name != name || !windowsServiceUsesSID(name) || !windowsServiceArgumentsMatch(name, definition.Arguments) {
		t.Fatal("carrier lost SCM account or exact command custody")
	}
	other := append([]string(nil), cfg.Arguments...)
	other[3] = "fedcba9876543210fedcba9876543210"
	if windowsServiceArgumentsMatch(name, other) || windowsServiceBaseNameFromName(name+"-extra") != "" || windowsServiceBaseNameFromName("PaperboatCarrier") != "" {
		t.Fatal("another generation's command or a malformed carrier name admitted")
	}
}

// Windows: the labels of a published carrier declaration are not compared (252b2ada1 changed them; Windows test machine, 2026-11-19).
func TestWindowsPublishedDeclarationIgnoresItsLabels(t *testing.T) {
	generation := "0123456789abcdef0123456789abcdef"
	cfg := Config{Platform: "windows", Kind: CarrierKind, Generation: generation, Executable: `C:\Program Files\Paperboat\releases\versions\2026.10.12.1\pb.exe`, User: "Paperboat", Arguments: []string{"daemon", "__runtime-carrier", "--generation", generation}}
	body, err := renderWindowsService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var definition windowsServiceDefinition
	if err := json.Unmarshal(body, &definition); err != nil {
		t.Fatal(err)
	}
	definition.DisplayName, definition.Description = definition.Name, "An older description"
	relabelled, _ := json.MarshalIndent(definition, "", "  ")
	if err := publishedAs(t, cfg, string(relabelled)).VerifyPublishedDefinition(); err != nil {
		t.Fatalf("a declaration that differs only in its labels was refused: %v", err)
	}
	definition.Executable = `C:\other.exe`
	other, _ := json.MarshalIndent(definition, "", "  ")
	if err := publishedAs(t, cfg, string(other)).VerifyPublishedDefinition(); !errors.Is(err, ErrInvalidDefinition) {
		t.Fatalf("a declaration for another executable was accepted: %v", err)
	}
}
