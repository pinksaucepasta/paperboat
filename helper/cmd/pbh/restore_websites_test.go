package main

import (
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/helper/internal/containers"
)

// One broken file of the owner's may not keep a restore from bringing Paperboat back, in either of its two runs of pbh apply; an
// apply that the owner runs still stops at it.
func TestARestoreGoesOnPastABrokenWebsite(t *testing.T) {
	h := newServerHarness(t)
	useSettings(t, serverEnvText(t))
	folder, installed := containers.SitesFolder, runApply
	t.Cleanup(func() { containers.SitesFolder, runApply = folder, installed })
	containers.SitesFolder = t.TempDir()
	broken := filepath.Join(containers.SitesFolder, "shop.caddy")
	if err := os.WriteFile(broken, make([]byte, 65<<10), 0o600); err != nil { // too large: refused before Caddy is asked
		t.Fatal(err)
	}
	apply := func(flags ...string) (string, error) {
		var out strings.Builder
		err := run(t.Context(), append([]string{"apply", "--check", "--tls", "internal", "--state-dir", h.dir,
			"--server-image", "example.test/server:1" + testDigest, "--proxy-image", "caddy:2" + testDigest}, flags...), &out)
		return out.String(), err
	}
	if _, err := apply(); err == nil || !strings.Contains(err.Error(), broken) {
		t.Fatalf("an apply of the owner's: %v", err)
	}
	var last []string
	runApply = func(_ context.Context, _ io.Writer, flags ...string) error { last = flags; return nil }
	if err := (&restore{out: io.Discard}).finish(t.Context()); err != nil || slices.Contains(last, "--restoring") {
		t.Fatalf("the last step: %v %v", last, err)
	}
	for _, flags := range [][]string{{"--restoring"}, last} {
		said, err := apply(flags...)
		if err != nil || !strings.Contains(said, broken) || !strings.Contains(said, "then run pbh apply") {
			t.Errorf("%v: %v\n%s", flags, err, said)
		}
	}
}
