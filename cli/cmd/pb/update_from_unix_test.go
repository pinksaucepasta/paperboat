//go:build linux || darwin

package main

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/adminapi"
)

// Restores main 15fc66e584 TestUpdateFromAFileThatCouldNotBeInspectedKeepsItsLocalFailure: a release file this
// account may not read keeps its permission failure (local_io); only a file that is not there is the unreadable-source
// refusal. Neither reaches the service.
func TestUpdateFromAFileThatCouldNotBeInspectedKeepsItsLocalFailure(t *testing.T) {
	original := adminDo
	t.Cleanup(func() { adminDo = original })
	adminDo = func(context.Context, adminapi.Request) (adminapi.Response, error) {
		t.Fatal("the service was asked to install a file pb could not check")
		return adminapi.Response{}, nil
	}
	command := updateCommand()
	command.SilenceUsage, command.SilenceErrors = true, true
	missing := filepath.Join(t.TempDir(), "missing")
	command.SetArgs([]string{"--from", missing})
	err := command.ExecuteContext(t.Context())
	if result := classifyCLIJSONError(err); result.Code != "update_source_unreadable" {
		t.Fatalf("a missing file was classified %+v (%v)", result, err)
	}

	if os.Geteuid() == 0 {
		t.Skip("root can read any directory")
	}
	locked := filepath.Join(t.TempDir(), "locked")
	if err := os.Mkdir(locked, 0o700); err != nil {
		t.Fatal(err)
	}
	release := filepath.Join(locked, "pb")
	if err := os.WriteFile(release, []byte("hello\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(locked, 0); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(locked, 0o700) })
	command = updateCommand()
	command.SilenceUsage, command.SilenceErrors = true, true
	command.SetArgs([]string{"--from", release})
	err = command.ExecuteContext(t.Context())
	if result := classifyCLIJSONError(err); !errors.Is(err, fs.ErrPermission) || result.Code == "update_source_unreadable" || result.Category != "local_io" {
		t.Fatalf("a permission failure was classified %+v (%v)", result, err)
	}
}
