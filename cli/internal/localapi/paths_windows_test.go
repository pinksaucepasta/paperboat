//go:build windows

package localapi

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// The work pipe is named for the login user's SID (D9): paperboatd and the login user address the same pipe, and
// another account's pipe never takes that name.
func TestWindowsPathsUseTheOwnersWorkPipe(t *testing.T) {
	t.Setenv(localtestroot.EnvName, "")
	root := `C:\ProgramData\Paperboat\user\runtime\daemon`
	paths, err := WindowsPaths(root, "S-1-5-21-1-2-3-1001")
	if err != nil {
		t.Fatal(err)
	}
	if want := statedir.WorkPipe("S-1-5-21-1-2-3-1001"); paths.SocketPath != want {
		t.Fatalf("pipe %q, want %q", paths.SocketPath, want)
	}
}

func TestWindowsPathsRejectsInvalidOwner(t *testing.T) {
	if _, err := WindowsPaths(`C:\state`, "not-a-sid"); err == nil {
		t.Fatal("invalid owner SID accepted")
	}
}

func TestWorkPeerAllowedOwnerSystemAndAdmins(t *testing.T) {
	config := ServerConfig{OwnerSID: "S-1-5-21-1-2-3-1001"}
	for _, c := range []struct {
		peer    Peer
		allowed bool
	}{
		{Peer{SID: "S-1-5-21-1-2-3-1001"}, true},
		{Peer{SID: "S-1-5-18"}, true},
		{Peer{SID: "S-1-5-21-1-2-3-1002", Admin: true}, true},
		{Peer{SID: "S-1-5-21-1-2-3-1002"}, false},
		{Peer{}, false},
	} {
		if got := WorkPeerAllowed(c.peer, config); got != c.allowed {
			t.Errorf("%+v allowed=%v, want %v", c.peer, got, c.allowed)
		}
	}
}
