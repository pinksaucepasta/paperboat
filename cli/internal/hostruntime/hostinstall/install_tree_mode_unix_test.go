//go:build linux || darwin

package hostinstall

import (
	"context"
	"os"
	"path/filepath"
	"syscall"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

// Old ensureInstallTree (5de27f71b6 install_state_unix.go:739): a strict root umask or a binary folder left 0700
// must not keep pb out of the login user's reach (the host child runs it as that user).
func TestInstallOpensTheBinaryFoldersToTheLoginUser(t *testing.T) {
	for name, existing := range map[string]bool{"created under umask 077": false, "left 0700 by an earlier install": true} {
		t.Run(name, func(t *testing.T) {
			h, _ := testHost(t, "darwin")
			created := filepath.Join(filepath.Dir(h.binary), "Paperboat")
			h.binary = filepath.Join(created, "bin", "pb")
			if existing {
				if err := os.MkdirAll(filepath.Dir(h.binary), 0o700); err != nil {
					t.Fatal(err)
				}
				if err := os.Chmod(filepath.Dir(h.binary), 0o700); err != nil {
					t.Fatal(err)
				}
			}
			syscall.Umask(0o077) // testHost restores its own umask at cleanup
			request := ServiceRequest{Executable: sourceBinary(t), ControlURL: "https://pprbt.example", Source: installsource.Source{Version: "1"}}
			if err := h.install(context.Background(), request, loginAccount, nil); err != nil {
				t.Fatal(err)
			}
			for _, dir := range []string{created, filepath.Dir(h.binary)} {
				info, err := os.Stat(dir)
				if err != nil {
					t.Fatal(err)
				}
				if existing && dir == created {
					continue // not created by this install, and not the binary's own folder: left as it was
				}
				if perm := info.Mode().Perm(); perm&0o055 != 0o055 {
					t.Fatalf("%s is mode %v: the login user cannot reach pb", dir, perm)
				}
			}
		})
	}
}
