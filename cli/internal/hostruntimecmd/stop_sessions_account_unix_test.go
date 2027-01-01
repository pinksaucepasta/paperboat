//go:build linux || darwin

package hostruntimecmd

import (
	"io"
	"os"
	"os/user"
	"path/filepath"
	"strings"
	"testing"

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
