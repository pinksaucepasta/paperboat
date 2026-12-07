//go:build windows

package hostruntimecmd

import "testing"

// a Windows test VM, 2026-11-10: the local daemon's service could not read its installation and exited before the service
// dispatcher. SCM logged "did not respond to the start request", the install timed out after 30 s, and the cause was
// written nowhere.
func TestAServiceThatCannotReadItsInstallationLeavesTheCauseInItsLog(t *testing.T) {
	var names []string
	var causes []error
	previous := recordServiceEntryFailure
	t.Cleanup(func() { recordServiceEntryFailure = previous })
	recordServiceEntryFailure = func(name string, err error) { names, causes = append(names, name), append(causes, err) }

	if _, err := resolveWindowsServiceInstance("PaperboatLocalDaemon", nil); err == nil {
		t.Fatal("an absent installation was resolved")
	}
	if len(names) != 1 || names[0] != "PaperboatLocalDaemon" || causes[0] == nil {
		t.Fatalf("recorded %v %v", names, causes)
	}
	for _, args := range [][]string{{"--instance", `..\..\Windows`}, {"--instance"}, {"--unexpected"}} {
		if _, err := resolveWindowsServiceInstance("PaperboatLocalDaemon", args); err == nil {
			t.Fatalf("%v was resolved", args)
		}
	}
	if len(names) != 1 {
		t.Fatalf("invalid arguments were logged: %v", names)
	}
}
