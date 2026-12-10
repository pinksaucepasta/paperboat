//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// F14-03 (disk full): an install that cannot copy pb changes nothing and goes no further: no unit, no record, no
// state directory, no folder it created, and the service manager is never called.
func TestInstallRefusedForDiskSpaceChangesNothingAndStopsThere(t *testing.T) {
	h, commands := testHost(t, "linux")
	top := filepath.Join(filepath.Dir(filepath.Dir(h.binary)), "opt")
	h.binary = filepath.Join(top, "paperboat", "bin", "pb")
	h.readExecutable = func(string, int, installsource.Source) ([]byte, error) {
		return nil, fmt.Errorf("reading the supplied pb: %w", syscall.ENOSPC)
	}
	request := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}}
	err := h.install(context.Background(), request, loginAccount, nil)
	if !errors.Is(err, syscall.ENOSPC) {
		t.Fatalf("install on a full disk = %v, want ENOSPC", err)
	}
	if len(*commands) != 0 {
		t.Fatalf("a refused install went on to the service manager: %q", *commands)
	}
	for _, path := range []string{top, h.unitPath, statedir.InstallFile(), statedir.Base(), statedir.RunDir()} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s left after a refused install: %v", path, err)
		}
	}
}
