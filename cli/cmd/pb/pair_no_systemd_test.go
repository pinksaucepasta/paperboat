package main

import (
	"bytes"
	"context"
	"io"
	"runtime"
	"strings"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
)

// Root without systemd with a token (the console's one-liner): pair starts pb daemon --foreground itself, with that
// token, and never reaches the service bootstrap.
func TestPairWithoutSystemdStartsTheForegroundDaemonWithTheToken(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd and its foreground hint exist only on Linux")
	}
	old := hostruntimecmd.NoSystemd
	oldEUID := pairEUID
	hostruntimecmd.NoSystemd, pairEUID = func() bool { return true }, func() int { return 0 }
	t.Cleanup(func() { hostruntimecmd.NoSystemd, pairEUID = old, oldEUID })
	command := pairCommand()
	command.SetContext(withAuthDependencies(t.Context(), func(d *authDependencies) {
		d.pairBootstrap = func(context.Context, []string, io.Reader, io.Writer, io.Writer) int {
			t.Fatal("pair reached the bootstrap on a machine without systemd")
			return 1
		}
	}))
	oldStart := startForegroundDaemon
	var gotToken string
	startForegroundDaemon = func(_ context.Context, token, _ string, _ io.Writer) error { gotToken = token; return nil }
	t.Cleanup(func() { startForegroundDaemon = oldStart })
	command.PersistentFlags().String("server", "", "") // the root command's flag
	var stdout, stderr bytes.Buffer
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	command.SetArgs([]string{"--enrollment-token", "SECRETTOKEN123"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	if gotToken != "SECRETTOKEN123" {
		t.Fatalf("foreground daemon started with token %q", gotToken)
	}
	if strings.Contains(stderr.String(), "SECRETTOKEN123") {
		t.Fatalf("message = %q", stderr.String())
	}
}

// Without a token nothing can enroll: pair changes nothing and prints how to run the foreground daemon.
func TestPairWithoutSystemdOrTokenPrintsTheForegroundCommand(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd and its foreground hint exist only on Linux")
	}
	old, oldEUID, oldStart := hostruntimecmd.NoSystemd, pairEUID, startForegroundDaemon
	hostruntimecmd.NoSystemd, pairEUID = func() bool { return true }, func() int { return 0 }
	startForegroundDaemon = func(context.Context, string, string, io.Writer) error {
		t.Fatal("a daemon was started without a token")
		return nil
	}
	t.Cleanup(func() { hostruntimecmd.NoSystemd, pairEUID, startForegroundDaemon = old, oldEUID, oldStart })
	command := pairCommand()
	var stdout, stderr bytes.Buffer
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	t.Setenv("PB_RECIPE", "")
	command.SetArgs(nil)
	err := command.Execute()
	if err == nil || !strings.Contains(err.Error(), "daemon --foreground") || !strings.Contains(err.Error(), "no systemd") {
		t.Fatalf("pair without systemd or token must fail with the foreground command, got %v", err)
	}
}

// G-35: PB_RECIPE alone in a container enrolled nothing and exited 0 with paired:false. It must fail, in JSON too.
func TestPairWithoutSystemdFromRecipeFails(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd exists only on Linux")
	}
	old, oldEUID := hostruntimecmd.NoSystemd, pairEUID
	hostruntimecmd.NoSystemd, pairEUID = func() bool { return true }, func() int { return 0 }
	t.Cleanup(func() { hostruntimecmd.NoSystemd, pairEUID = old, oldEUID })
	t.Setenv("PB_RECIPE", "pbr_k7f3q9xa2m_x")
	command := pairCommand()
	var stdout, stderr bytes.Buffer
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	command.SetArgs([]string{"--json"})
	err := command.Execute()
	if err == nil || !strings.Contains(err.Error(), "recipe token cannot pair") {
		t.Fatalf("err = %v", err)
	}
	if !strings.Contains(stdout.String(), `"no_systemd"`) {
		t.Fatalf("json = %q", stdout.String())
	}
}

// A non-root user without systemd (a container run with --user) is not refused: it goes on to pair (and the
// bootstrap starts its own detached service). Root keeps the no_systemd refusal above.
func TestPairWithoutSystemdAsNonRootIsNotRefused(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd exists only on Linux")
	}
	old, oldEUID := hostruntimecmd.NoSystemd, pairEUID
	hostruntimecmd.NoSystemd, pairEUID = func() bool { return true }, func() int { return 1000 }
	t.Cleanup(func() { hostruntimecmd.NoSystemd, pairEUID = old, oldEUID })
	t.Setenv("PAPERBOAT_RUNTIME_STATE_ROOT", t.TempDir())
	command := pairCommand()
	command.PersistentFlags().String("server", "", "") // the root command's flag
	command.SetContext(withAuthDependencies(t.Context(), func(d *authDependencies) {
		d.pairBootstrap = func(context.Context, []string, io.Reader, io.Writer, io.Writer) int { return 1 }
	}))
	var stdout, stderr bytes.Buffer
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	command.SetArgs([]string{"--json", "--enrollment-token", "SECRETTOKEN123"})
	_ = command.Execute()
	if strings.Contains(stdout.String(), "no_systemd") || strings.Contains(stderr.String(), "daemon --foreground") {
		t.Fatalf("non-root pair was refused like root: stdout=%q stderr=%q", stdout.String(), stderr.String())
	}
}
