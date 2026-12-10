//go:build windows

package service

import (
	"encoding/json"
	"strings"
	"testing"
)

// An instance-suffixed service name binds its --instance argument: windowsServiceInstanceFromName gives the suffix,
// the exact-command check admits only that instance, and a generational name (carrier, hostd) has no instance, so a
// generation can never be read as one.
func TestWindowsServiceNameBindsItsInstance(t *testing.T) {
	instance := "system"
	args := []string{"daemon", "__runtime-updated", "--instance", instance}
	cfg := Config{Platform: "windows", Kind: UpdaterKind, Instance: instance, Executable: `C:\Program Files\Paperboat\releases\versions\2026.10.12.1\pb.exe`, User: "Paperboat", Arguments: args}
	body, err := renderWindowsService(cfg)
	if err != nil {
		t.Fatal(err)
	}
	var definition windowsServiceDefinition
	if err := json.Unmarshal(body, &definition); err != nil {
		t.Fatal(err)
	}
	name := definition.Name
	if name != WindowsUpdaterName+"-"+instance || windowsServiceInstanceFromName(name) != instance || !windowsServiceUsesSID(name) || !windowsServiceArgumentsMatch(name, definition.Arguments) {
		t.Fatalf("%q lost its instance, SCM account or exact command binding", name)
	}
	other := append([]string(nil), args...)
	other[3] = "other"
	if windowsServiceArgumentsMatch(name, other) || windowsServiceArgumentsMatch(name, args[:2]) {
		t.Fatal("another instance's command or a command without the instance admitted")
	}
	generation := strings.Repeat("a", 32)
	for generational, role := range map[string]string{"PaperboatCarrier-" + generation: "__runtime-carrier", "PaperboatHostd-" + generation: "__runtime-hostd"} {
		if got := windowsServiceInstanceFromName(generational); got != "" {
			t.Fatalf("%s: generation read as instance %q", generational, got)
		}
		if windowsServiceArgumentsMatch(generational, []string{"daemon", role, "--generation", generation, "--instance", generation}) {
			t.Fatalf("%s: an --instance argument admitted on a generational service", generational)
		}
	}
	for _, name := range []string{"PaperboatUpdated-bad name", "PaperboatUpdatedsystem", "Foreign-" + instance, WindowsUpdaterName} {
		if got := windowsServiceInstanceFromName(name); got != "" {
			t.Fatalf("%q: instance %q from a name without a valid suffix", name, got)
		}
	}
}
