//go:build linux || darwin

package daemoncmd

import (
	"errors"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localapi"
)

// A run directory so long that the work socket path exceeds the unix limit refuses the whole layout with the
// wrapped resolution error and no partial layout, instead of a socket address that can never be bound.
func TestCovR2HostChildACurrentHostChildLayoutRefusesOverlongWorkSocket(t *testing.T) {
	root := t.TempDir()
	run := filepath.Join(root, strings.Repeat("r", 110))
	t.Cleanup(statedir.SetBaseForTest(filepath.Join(root, "base"), run))
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", "")

	layout, err := currentHostChildLayout()
	if err == nil {
		t.Fatalf("layout %+v, want refusal for the over-long work socket %q", layout, filepath.Join(run, "user", "pb.sock"))
	}
	if !strings.Contains(err.Error(), "resolving the work socket failed") {
		t.Fatalf("err = %v, want it to name resolving the work socket", err)
	}
	if !errors.Is(err, localapi.ErrInvalidConfig) {
		t.Fatalf("err = %v, want localapi.ErrInvalidConfig", err)
	}
	if layout != (hostChildLayout{}) {
		t.Fatalf("layout = %+v, want zero on refusal", layout)
	}
}
