//go:build linux || darwin

package hostruntimecmd

import (
	"errors"
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
)

// A deleted login user, or one whose uid changed, has nothing to stop: set-user to another account must not fail.
func TestStopSessionsOfAGoneAccountIsNothingToDo(t *testing.T) {
	dir := t.TempDir()
	platform := &unixPlatform{executable: filepath.Join(dir, "absent"), stdout: io.Discard, stderr: io.Discard, account: lookupChildAccount}
	current, err := user.Current()
	if err != nil {
		t.Fatal(err)
	}
	for _, record := range []statedir.Install{
		{LoginUser: "pb-no-such-user", UID: 4242},
		{LoginUser: current.Username, UID: os.Getuid() + 1},
	} {
		if err := platform.StopSessions(t.Context(), record); err != nil {
			t.Fatalf("%+v: %v, want nil", record, err)
		}
	}
}

// Its sessions process still runs under the recorded uid: it is ended without an account to run --stop as.
func TestStopSessionsOfAGoneAccountEndsItsProcesses(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	installed := filepath.Join(root, "bin", "pb")
	strayCopy(t, installed)
	stray := strayStart(t, installed, root, "daemon", "__sessions")
	platform := &unixPlatform{executable: installed, stdout: io.Discard, stderr: io.Discard,
		account: func(statedir.Install) (childAccount, error) {
			return childAccount{}, accountGone{errors.New("deleted")}
		}}
	if err := platform.StopSessions(t.Context(), statedir.Install{LoginUser: "gone", UID: os.Getuid()}); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stray:
	case <-time.After(10 * time.Second):
		t.Fatal("the gone account's sessions process is still running")
	}
}

// The error of a failed stop carries what the stop said, not only its exit status.
func TestStopSessionsErrorSaysWhatDidNotEnd(t *testing.T) {
	dir := t.TempDir()
	script := sessionsWriteScript(t, dir, "#!/bin/sh\necho 'the terminals process 12 did not end' >&2\nexit 1\n")
	platform := &unixPlatform{executable: script, stdout: io.Discard, stderr: io.Discard, account: testSessionsAccount(dir)}
	err := platform.StopSessions(t.Context(), statedir.Install{LoginUser: "self", Home: dir})
	if err == nil || !strings.Contains(err.Error(), "terminals process 12 did not end") {
		t.Fatalf("StopSessions = %v, want what the stop said", err)
	}
}
