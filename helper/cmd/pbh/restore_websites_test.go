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
	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
)

// One broken file of the owner's may not keep a restore from bringing Paperboat back, in either of its two runs of pbh apply; an
// apply that the owner runs still stops at it.
func TestARestoreGoesOnPastABrokenWebsite(t *testing.T) {
	dir := t.TempDir()
	folder, installed := containers.SitesFolder, runApply
	t.Cleanup(func() { containers.SitesFolder, runApply = folder, installed })
	containers.SitesFolder = t.TempDir()
	broken := filepath.Join(containers.SitesFolder, "shop.caddy")
	if err := os.WriteFile(broken, make([]byte, 65<<10), 0o600); err != nil { // too large: refused before Caddy is asked
		t.Fatal(err)
	}
	file, err := settings.Parse(serverEnvText(t))
	if err != nil {
		t.Fatal(err)
	}
	c := containers.ServerConfig{Domain: "pb.example.test", Email: "ops@example.test", TLS: containers.TLSInternal}
	apply := func(flags ...string) (bool, string, error) {
		cmd := applyCommandC()
		if err := cmd.ParseFlags(flags); err != nil {
			t.Fatal(err)
		}
		var out strings.Builder
		_, keep, err := readApplySites(t.Context(), dir, c, file, cmdFlags{cmd}, &out)
		return keep, out.String(), err
	}
	if _, _, err := apply(); err == nil || !strings.Contains(err.Error(), broken) {
		t.Fatalf("an apply of the owner's: %v", err)
	}
	var last []string
	runApply = func(_ context.Context, _ io.Writer, flags ...string) error { last = flags; return nil }
	if err := (&restore{out: io.Discard}).finish(t.Context()); err != nil || slices.Contains(last, "--restoring") {
		t.Fatalf("the last step: %v %v", last, err)
	}
	for _, flags := range [][]string{{"--restoring"}, last} {
		keep, said, err := apply(flags...)
		if err != nil || !keep || !strings.Contains(said, broken) || !strings.Contains(said, "then run pbh apply") {
			t.Errorf("%v: keep=%v %v\n%s", flags, keep, err, said)
		}
	}
}
