//go:build windows

package localapi

import (
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

// The work pipe has one fixed name: paperboatd (SYSTEM), an administrator terminal and the login user all address
// the same pipe; the server's ACL and per-connection token check decide who may use it.
func TestWindowsPathsUseTheFixedWorkPipe(t *testing.T) {
	t.Setenv(localtestroot.EnvName, "")
	root := `C:\ProgramData\Paperboat\user\runtime\daemon`
	paths, err := WindowsPaths(root, "S-1-5-21-1-2-3-1001")
	if err != nil {
		t.Fatal(err)
	}
	if paths.SocketPath != statedir.WorkPipe {
		t.Fatalf("pipe %q, want %q", paths.SocketPath, statedir.WorkPipe)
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
