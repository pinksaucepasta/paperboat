//go:build linux || darwin || windows

package machineguard

import (
	"bytes"
	"crypto/sha256"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// Any change to the guard's code must bump Revision, or older installs keep the unfixed guard.
func TestGuardRevisionMatchesItsSource(t *testing.T) {
	var names []string
	for _, pattern := range []string{"*.go", "../privatedomain/*.go"} { // the domain check moved out of here for the phone
		files, err := filepath.Glob(pattern)
		if err != nil {
			t.Fatal(err)
		}
		for _, n := range files {
			if !strings.HasSuffix(n, "_test.go") && n != "revision.go" {
				names = append(names, filepath.ToSlash(n))
			}
		}
	}
	sort.Strings(names)
	h := sha256.New()
	for _, n := range names {
		data, err := os.ReadFile(n)
		if err != nil {
			t.Fatal(err)
		}
		h.Write([]byte(n + "\n"))
		h.Write(bytes.ReplaceAll(data, []byte("\r\n"), []byte("\n"))) // a CRLF checkout hashes the same
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != RevisionSourceSHA256 {
		t.Fatalf("the machine guard's code changed: bump Revision (now %d) and set RevisionSourceSHA256 = %q in revision.go", Revision, got)
	}
}
