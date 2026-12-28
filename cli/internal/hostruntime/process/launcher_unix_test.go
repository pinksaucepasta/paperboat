//go:build darwin || linux

package process

import (
	"context"
	"io"
	"os"
	"runtime"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

type realShellSessions struct {
	adapter *pty.Adapter
	output  string
	exit    pty.ExitResult
}

func (s *realShellSessions) Create(ctx context.Context, request session.CreateRequest) (session.Snapshot, error) {
	process, err := s.adapter.Start(request.Command)
	if err != nil {
		return session.Snapshot{}, err
	}
	defer process.CloseIO()
	if _, err := process.Write([]byte("printf PAPERBOAT_LOGIN_SHELL_OK; exit 7\n")); err != nil {
		return session.Snapshot{}, err
	}
	output, err := io.ReadAll(process)
	if err != nil {
		return session.Snapshot{}, err
	}
	s.output = string(output)
	s.exit, err = process.Wait(ctx)
	return session.Snapshot{ID: request.ID}, err
}

func (*realShellSessions) Close(_ context.Context, id string) (session.Snapshot, error) {
	return session.Snapshot{ID: id}, nil
}

func TestRealShellLauncherStartsLoginShellInPTY(t *testing.T) {
	var shell string
	for _, candidate := range []string{"/bin/bash", "/usr/bin/bash", "/bin/zsh", "/bin/sh"} {
		info, err := os.Lstat(candidate)
		if err == nil && info.Mode().IsRegular() && info.Mode()&os.ModeSymlink == 0 {
			shell = candidate
			break
		}
	}
	if shell == "" {
		t.Skip("requires a canonical login shell executable")
	}
	workspace := t.TempDir()
	adapter, err := pty.NewAdapter(workspace)
	if err != nil {
		t.Fatal(err)
	}
	runtime := &realShellSessions{adapter: adapter}
	launcher, err := NewShellLauncher(shell, []string{"HOME=" + workspace, "PATH=/usr/bin:/bin", "SHELL=" + shell, "TERM=xterm"}, runtime)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	if _, err := launcher.Launch(ctx, LaunchRequest{ID: "ses_real_shell", Name: "real-shell", CWD: workspace, Dimensions: pty.Dimensions{Columns: 80, Rows: 24}}); err != nil {
		t.Fatal(err)
	}
	if runtime.exit.Code != 7 || !strings.Contains(runtime.output, "PAPERBOAT_LOGIN_SHELL_OK") {
		t.Fatalf("exit=%#v output=%q", runtime.exit, runtime.output)
	}
}

func TestShellEnvironmentGetsUTF8OnlyWhenNoLocaleIsSet(t *testing.T) {
	want := "C.UTF-8"
	if runtime.GOOS == "darwin" {
		want = "en_US.UTF-8"
	}
	if got := environmentValue(platformShellEnvironment("/bin/sh", []string{"TERM=xterm"}), "LANG"); got != want {
		t.Fatalf("LANG = %q, want %q", got, want)
	}
	for _, kept := range []string{"LANG=de_DE.ISO-8859-1", "LC_ALL=C", "LC_CTYPE=en_US.UTF-8"} {
		environment := platformShellEnvironment("/bin/sh", []string{kept})
		if len(environment) != 1 {
			t.Fatalf("%s: environment = %#v", kept, environment)
		}
	}
}

// Without root, terminals and commands get Paperboat's own certificate list, and the launcher accepts it.
func TestBaseEnvironmentNamesTheUserModeCertificateList(t *testing.T) {
	t.Setenv("PAPERBOAT_USER_MODE", "1")
	for _, name := range usermode.CABundleVariables {
		t.Setenv(name, "/state/ca-certificates.crt")
	}
	environment, err := BaseEnvironment("/bin/sh")
	if err != nil {
		t.Fatal(err)
	}
	for _, name := range usermode.CABundleVariables {
		if !slices.Contains(environment, name+"=/state/ca-certificates.crt") || !allowedEnvironment[name] {
			t.Fatalf("%s is missing from %q or not allowed", name, environment)
		}
	}
}

// In a container the state is on its volume: a terminal without XDG_STATE_HOME ran a pb that said it is signed out.
func TestBaseEnvironmentNamesTheUserModeDirectories(t *testing.T) {
	for _, mode := range []string{"1", "0"} {
		t.Setenv("PAPERBOAT_USER_MODE", mode)
		for _, name := range usermode.DirectoryVariables {
			t.Setenv(name, "/state")
		}
		environment, err := BaseEnvironment("/bin/sh")
		if err != nil {
			t.Fatal(err)
		}
		for _, name := range usermode.DirectoryVariables {
			if slices.Contains(environment, name+"=/state") != (mode == "1") || !allowedEnvironment[name] {
				t.Fatalf("user mode %s: %s in %q, allowed %t", mode, name, environment, allowedEnvironment[name])
			}
		}
	}
}
