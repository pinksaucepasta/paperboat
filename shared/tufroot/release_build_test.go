//go:build !e2etest

package tufroot

import (
	"bytes"
	"os"
	"strings"
	"testing"
)

// A build without the e2etest tag trusts only the committed production root: any other root (the end-to-end suite's
// throwaway one included) fails TUF verification at its first signature check.
func TestReleaseBuildTrustsOnlyTheCommittedRoot(t *testing.T) {
	committed, err := os.ReadFile("trusted-root.json")
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(TrustedRoot, committed) {
		t.Fatal("TrustedRoot is not the committed trusted-root.json")
	}
}

// The e2etest seam (a linked test root and artifact host) exists only in builds with that tag; the release
// workflow and asset builder must never set it or link its variables.
func TestReleaseBuildsNeverSetE2ETestTag(t *testing.T) {
	for _, path := range []string{"../../.github/workflows/release.yml", "../../cli/tools/build-release-asset.sh"} {
		raw, err := os.ReadFile(path)
		if err != nil {
			t.Fatal(err)
		}
		for _, banned := range []string{"e2etest", "e2eRoot", "e2eDownloadHost"} {
			if strings.Contains(string(raw), banned) {
				t.Errorf("%s mentions %q: release builds must never build the e2e update seam", path, banned)
			}
		}
	}
}
