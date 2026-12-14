//go:build linux || darwin

package hostinstall

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// A failed first install rolls back everything it made except paperboatd's log, which holds why the service did not
// start (macOS 2026-12-11: the rollback deleted root/paperboatd.log with the host child's fork/exec error in it).
func TestAFailedFirstInstallKeepsThePaperboatdLog(t *testing.T) {
	h, _ := testHost(t, "linux")
	log := filepath.Join(statedir.RootDir(), "paperboatd.log")
	h.ready = func(context.Context) error {
		if err := os.MkdirAll(filepath.Dir(log), 0o700); err != nil {
			t.Error(err)
		}
		if err := os.WriteFile(log, []byte("paperboatd: starting the host child failed: fork/exec /x: invalid argument\n"), 0o600); err != nil {
			t.Error(err)
		}
		return errors.New("host child not ready")
	}
	h.readyWait = 0
	request := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}}
	if err := h.install(t.Context(), request, loginAccount, nil); err == nil {
		t.Fatal("the install succeeded with a host child that never became ready")
	}
	if body, err := os.ReadFile(log); err != nil || len(body) == 0 {
		t.Fatalf("the rollback removed paperboatd's log: %v", err)
	}
	for _, path := range []string{h.binary, h.unitPath, statedir.InstallFile()} {
		if _, err := os.Lstat(path); !errors.Is(err, os.ErrNotExist) {
			t.Errorf("%s left behind after a failed first install: %v", path, err)
		}
	}
	entries, err := os.ReadDir(statedir.Base())
	if err != nil || len(entries) != 1 || entries[0].Name() != "root" {
		t.Fatalf("the state directory kept more than root/paperboatd.log: %v %v", entries, err)
	}
}
