//go:build linux

package runtime_test

import (
	"context"
	"os"
	"path/filepath"
	"regexp"
	"strconv"
	"testing"
	"time"

	runtimeconfig "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/config"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/pty"
	hostruntime "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/runtime"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/session"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/sessionowner"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
	"github.com/pinksaucepasta/paperboat/cli/internal/localtestroot"
)

var tickPattern = regexp.MustCompile(`tick(\d+)`)

// A terminal lives in the sessions process (pb daemon __sessions), not in the host child: when the host child ends
// (a crash, a paperboatd restart, an update) and a new one connects, the same terminal is still there and its output
// goes on.
func TestTerminalsSurviveAHostChildRestart(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("run as the login user, as paperboatd runs the sessions process")
	}
	base, err := os.MkdirTemp("", "pbs-") // short: the sessions socket path is bounded
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.RemoveAll(base) })
	t.Setenv(localtestroot.EnvName, base)
	// The test binary and its directories belong to this user, not root: user mode trusts them as an install would.
	t.Setenv(usermode.Env, "1")
	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	sessionsCtx, stopSessions := context.WithCancel(ctx)
	sessionsDone := make(chan error, 1)
	go func() { sessionsDone <- hostruntimecmd.RunSessionsChild(sessionsCtx) }()
	t.Cleanup(func() { stopSessions(); <-sessionsDone })
	_, source, err := installsource.Current()
	if err != nil {
		t.Fatal(err)
	}
	generation, err := sessionowner.VersionGeneration(source.SHA256)
	if err != nil {
		t.Fatal(err)
	}
	waited := make(chan error, 1)
	go func() { waited <- sessionowner.WaitSessions(ctx, generation) }()
	select {
	case err := <-waited:
		if err != nil {
			t.Fatalf("the sessions process did not start: %v", err)
		}
	case err := <-sessionsDone:
		sessionsDone <- err
		t.Fatalf("the sessions process ended at start: %v", err)
	}
	cfg := runtimeconfig.Config{StateRoot: statedir.RuntimeDir()}
	previousStarter := hostruntime.StartSessionsOwner
	hostruntime.StartSessionsOwner = func(context.Context) error { return nil } // the sessions process already runs
	t.Cleanup(func() { hostruntime.StartSessionsOwner = previousStarter })
	hostChild := func() (*sessionowner.Connections, *session.RemoteManager) {
		t.Helper()
		connections, err := hostruntime.ProductionSessionOwners(ctx, cfg, os.Getenv)
		if err != nil {
			t.Fatal(err)
		}
		sessions, err := connections.Service()
		if err != nil {
			t.Fatal(err)
		}
		return connections, sessions
	}
	latestTick := func(sessions *session.RemoteManager, id, attachment string) int {
		t.Helper()
		attached, err := sessions.Attach(id, attachment, 0)
		if err != nil {
			t.Fatalf("attach: %v", err)
		}
		defer attached.Replay.Release()
		latest := -1
		for _, event := range attached.Replay.Events {
			for _, match := range tickPattern.FindAllSubmatch(event.Data, -1) {
				if n, err := strconv.Atoi(string(match[1])); err == nil && n > latest {
					latest = n
				}
			}
		}
		_ = sessions.Detach(id, attachment)
		return latest
	}
	waitTick := func(sessions *session.RemoteManager, id, attachment string, after int) int {
		t.Helper()
		for {
			if n := latestTick(sessions, id, attachment); n > after {
				return n
			}
			select {
			case <-ctx.Done():
				t.Fatalf("output stopped after tick%d", after)
			case <-time.After(50 * time.Millisecond):
			}
		}
	}
	first, sessions := hostChild()
	shell := filepath.Join(base, "workspace")
	if err := os.Mkdir(shell, 0o700); err != nil {
		t.Fatal(err)
	}
	created, err := sessions.Create(ctx, session.CreateRequest{Name: "survives", Command: pty.Command{
		Path: "/bin/sh", Args: []string{"-c", "i=0; while :; do echo tick$i; i=$((i+1)); sleep 0.1; done"},
		Env: []string{"PATH=/usr/bin:/bin", "TERM=xterm"}, CWD: shell, Dimensions: pty.Dimensions{Columns: 80, Rows: 24},
	}})
	if err != nil {
		t.Fatalf("create terminal: %v", err)
	}
	before := waitTick(sessions, created.ID, "before", -1)
	first.Close() // the host child ends

	second, again := hostChild() // paperboatd starts a new one
	t.Cleanup(second.Close)
	after := waitTick(again, created.ID, "after", before)
	if listed := again.List(); len(listed) != 1 || listed[0].ID != created.ID {
		t.Fatalf("after the restart the terminals are %+v, want only %s", listed, created.ID)
	}
	t.Logf("tick%d before the restart, tick%d after", before, after)
	if _, err := again.Close(ctx, created.ID); err != nil {
		t.Fatalf("close terminal: %v", err)
	}
}
