//go:build windows

package hostruntimecmd

import (
	"context"
	"errors"
	"path/filepath"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// The login user's --stop may be refused (a UAC-filtered token and a process started with the full one): the service
// ends the sessions process itself.
func TestStopSessionsServiceEndsWhatTheLoginUserCannot(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(root, "bin", "pb.exe")
	strayCopy(t, installed)
	stray := strayStart(t, installed, root, "daemon", "__sessions")
	replaced := userDirChild
	userDirChild = func(*windowsPlatform, context.Context, statedir.Install, []string, []byte, int, string) ([]byte, error) {
		return nil, errors.New("pb daemon __sessions --stop exited with code 1")
	}
	t.Cleanup(func() { userDirChild = replaced })
	sid, err := currentWindowsSID()
	if err != nil {
		t.Fatal(err)
	}
	log, closeLog := openPaperboatdLog()
	defer closeLog()
	platform := &windowsPlatform{executable: installed, log: log}
	if err := platform.StopSessions(t.Context(), statedir.Install{SID: sid}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stray:
	case <-time.After(10 * time.Second):
		t.Fatal("the sessions process is still running")
	}
}
