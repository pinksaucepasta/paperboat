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

func TestPairWithoutSystemdChangesNothingAndPrintsTheForegroundCommand(t *testing.T) {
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
	var stdout, stderr bytes.Buffer
	command.SetOut(&stdout)
	command.SetErr(&stderr)
	command.SetArgs([]string{"--enrollment-token", "SECRETTOKEN123"})
	if err := command.Execute(); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(stderr.String(), "daemon --foreground") || !strings.Contains(stderr.String(), "no systemd") || strings.Contains(stderr.String(), "SECRETTOKEN123") {
		t.Fatalf("message = %q", stderr.String())
	}
}

// A non-root user without systemd (a container run with --user) pairs: the bootstrap starts its own detached daemon.
func TestPairWithoutSystemdAsNonRootReachesTheBootstrap(t *testing.T) {
	if runtime.GOOS != "linux" {
		t.Skip("systemd exists only on Linux")
	}
	old, oldEUID := hostruntimecmd.NoSystemd, pairEUID
	hostruntimecmd.NoSystemd, pairEUID = func() bool { return true }, func() int { return 1000 }
	t.Cleanup(func() { hostruntimecmd.NoSystemd, pairEUID = old, oldEUID })
	reached := false
	command := pairCommand()
	command.PersistentFlags().String("server", "", "") // the root command's flag
	command.SetContext(withAuthDependencies(t.Context(), func(d *authDependencies) {
		d.pairBootstrap = func(context.Context, []string, io.Reader, io.Writer, io.Writer) int {
			reached = true
			return 1
		}
	}))
	command.SetOut(io.Discard)
	command.SetErr(io.Discard)
	command.SetArgs([]string{"--enrollment-token", "SECRETTOKEN123"})
	_ = command.Execute()
	if !reached {
		t.Fatal("non-root pair without systemd stopped before the bootstrap")
	}
}
