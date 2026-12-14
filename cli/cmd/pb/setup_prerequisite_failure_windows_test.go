package main

import (
	"context"
	"errors"
	"io"
	"path/filepath"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/api"
	"github.com/pinksaucepasta/paperboat/cli/internal/command"
)

// Report §5/T5(1): the Windows branch of setup (setup_command.go:278) must stop when the OpenSSH prerequisite
// fails — before the sign-in/backend is ever touched — instead of setting up against a machine whose sshd was
// never prepared. Windows-only because the branch itself is runtime.GOOS-gated.
func TestSetupStopsWhenOpenSSHPrerequisiteFails(t *testing.T) {
	root := commandRuntimeTestRoot(t)
	stateRoot := filepath.Join(root, "identity")
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", stateRoot)
	t.Setenv("XDG_RUNTIME_DIR", root)
	prerequisiteErr := errors.New("OpenSSH prerequisite refused")
	prerequisiteCalls, backendCalls := 0, 0
	ctx := withInstallDependencies(t.Context(), func(d *installDependencies) {
		d.setupPrerequisites = func(context.Context) (uint16, error) {
			prerequisiteCalls++
			return 0, prerequisiteErr
		}
		d.setupBackend = func(*command.Context) (*api.Client, error) {
			backendCalls++
			return nil, errors.New("setup backend must not be called after a prerequisite failure")
		}
	})
	configPath := filepath.Join(root, "config.json")
	writeTestProfile(t, root, configPath, "https://api.example.test")
	cmd := newRootCommand()
	cmd.SetOut(io.Discard)
	cmd.SetErr(io.Discard)
	cmd.SetArgs([]string{"--config", configPath, "setup", "--state-root", stateRoot, "--name", "studio"})
	err := cmd.ExecuteContext(ctx)
	if prerequisiteCalls != 1 {
		t.Fatalf("prerequisite calls = %d, want 1 (err=%v)", prerequisiteCalls, err)
	}
	if backendCalls != 0 {
		t.Fatalf("setup backend called %d times after prerequisite failure, want 0", backendCalls)
	}
	if err == nil || !errors.Is(err, prerequisiteErr) || !strings.Contains(err.Error(), "prepare Windows OpenSSH") {
		t.Fatalf("setup error = %v, want the Windows OpenSSH prerequisite refusal", err)
	}
}
