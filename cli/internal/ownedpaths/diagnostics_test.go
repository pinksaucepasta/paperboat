package ownedpaths

import "testing"

// TestDiagnosticsRecordsAreOwned: pb doctor reads last-setup-failure.json, so a copy left by uninstall would report an
// old failure on the next fresh install. Every diagnostics record pb writes is owned in each platform's state layout.
func TestDiagnosticsRecordsAreOwned(t *testing.T) {
	layouts := map[string][]string{
		"linux (XDG state)":        {"/home/u/.local/state/paperboat", "diagnostics"},
		"macOS":                    {"/Users/u/Library/Application Support/Paperboat", "state", "diagnostics"},
		"windows (LOCALAPPDATA)":   {"C:/Users/u/AppData/Local/Paperboat", "state", "diagnostics"},
		"statedir: the local API":  {"/var/lib/paperboat/user", "runtime", "daemon", "diagnostics"},
		"statedir: beside runtime": {"/var/lib/paperboat/user", "diagnostics"},
	}
	for layout, path := range layouts {
		tree := ForRoot(path[0])
		for _, name := range path[1:] {
			var ok bool
			if tree, ok = tree.Child(name); !ok {
				t.Fatalf("%s: %s is not owned", layout, name)
			}
		}
		for _, name := range []string{"writer.lock", "last-setup-failure.json", ".last-setup-failure.json123", "last-unexpected-failure.txt", "sentry-flood.json"} {
			if _, ok := tree.Child(name); !ok {
				t.Errorf("%s: diagnostics/%s is not owned; pb uninstall would leave it", layout, name)
			}
		}
		failures, ok := tree.Child("failures")
		for _, name := range []string{"writer.lock", "events-00000000000000000001-00.ndjson"} {
			if _, owned := failures.Child(name); !ok || !owned {
				t.Errorf("%s: diagnostics/failures/%s is not owned; pb uninstall would leave it", layout, name)
			}
		}
	}
}
