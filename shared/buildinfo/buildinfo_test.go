package buildinfo

import (
	"strings"
	"testing"
)

func TestLineNamesTheSourceCommit(t *testing.T) {
	version, commit := Version, Commit
	t.Cleanup(func() { Version, Commit = version, commit })
	sha := strings.Repeat("a", 40)
	for built, want := range map[string]string{
		"":        "pbh 2026.01.02.3",
		"unknown": "pbh 2026.01.02.3",
		sha:       "pbh 2026.01.02.3 (revision " + sha + ")",
	} {
		Version, Commit = "2026.01.02.3", built
		if got := Line("pbh"); got != want {
			t.Errorf("commit %q: %q", built, got)
		}
	}
}
