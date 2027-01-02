package installation

import (
	"os"
	"strings"
	"testing"
)

// The settings reference page names every setting pbh reads and every one it refuses.
func TestTheDocsPageListsEveryPbhSetting(t *testing.T) {
	page, err := os.ReadFile("../../docs/site/self-hosting/settings.mdx")
	if err != nil {
		t.Fatal(err)
	}
	names := append([]string{APIAddress, StorageHost, TrackerHost}, SetByPbh...)
	for name := range settings {
		names = append(names, name)
	}
	for _, name := range names {
		// The storage names pbh sets are given on the page as one prefix.
		if !strings.Contains(string(page), "`"+name+"`") && !strings.HasPrefix(name, "PAPERBOAT_DIAGNOSTICS_") {
			t.Errorf("the settings reference lacks %s", name)
		}
	}
}
