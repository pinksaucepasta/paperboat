//go:build !e2etest

package tufroot

import (
	"encoding/json"
	"os/exec"
	"reflect"
	"strings"
	"testing"
)

// The production root's role keys, pinned: a build without the e2etest tag trusts exactly these, so a throwaway
// root (the end-to-end suite's included) fails TUF verification at its first signature check. Rotating the root
// changes this list in the same commit.
var productionRoleKeys = map[string][]string{
	"root":      {"b08cffe4b98e780721fb3e5926ed19e17efb98bce0e6b45d9c1e2d37706c1983"},
	"targets":   {"9015e6ec8a3a982b490ed551c388f1bf0512c3130e3a1979118a4b7e4b057980"},
	"snapshot":  {"9015e6ec8a3a982b490ed551c388f1bf0512c3130e3a1979118a4b7e4b057980"},
	"timestamp": {"9015e6ec8a3a982b490ed551c388f1bf0512c3130e3a1979118a4b7e4b057980"},
}

func TestReleaseBuildTrustsOnlyTheProductionRoot(t *testing.T) {
	var root struct {
		Signed struct {
			Type  string                     `json:"_type"`
			Keys  map[string]json.RawMessage `json:"keys"`
			Roles map[string]struct {
				KeyIDs []string `json:"keyids"`
			} `json:"roles"`
		} `json:"signed"`
	}
	if err := json.Unmarshal(TrustedRoot, &root); err != nil || root.Signed.Type != "root" {
		t.Fatalf("embedded root does not parse: %v", err)
	}
	got := map[string][]string{}
	for role, r := range root.Signed.Roles {
		got[role] = r.KeyIDs
	}
	if !reflect.DeepEqual(got, productionRoleKeys) {
		t.Fatalf("embedded root role keys %v, want the production keys %v", got, productionRoleKeys)
	}
	for id := range root.Signed.Keys {
		if id != productionRoleKeys["root"][0] && id != productionRoleKeys["targets"][0] {
			t.Errorf("embedded root carries an unknown key %s", id)
		}
	}
}

// The e2etest seam (a linked test root and artifact host) exists only in builds with that tag. Only the seam's own Go
// files and Go tests may name it: no workflow, script, Makefile, Dockerfile or config in the repository can build with it.
func TestNoBuildOutsideTestsSetsE2ETestTag(t *testing.T) {
	out, err := exec.Command("git", "grep", "-l", "-I", "--full-name", "-e", "e2etest", "-e", "e2eRoot", "-e", "e2eDownloadHost", "--", ":/").Output()
	if err != nil {
		t.Fatalf("git grep: %v", err)
	}
	seam := map[string]bool{
		"shared/tufroot/tufroot.go": true, "shared/tufroot/tufroot_e2etest.go": true,
		"shared/releaseindex/download_host.go": true, "shared/releaseindex/download_host_e2etest.go": true,
		"cli/tools/tuf-repository/e2e_none.go": true, "cli/tools/tuf-repository/e2e_root.go": true,
	}
	for _, path := range strings.Fields(string(out)) {
		if !seam[path] && !strings.HasSuffix(path, "_test.go") {
			t.Errorf("%s names the e2etest seam: only the seam's files and Go tests may", path)
		}
	}
}
