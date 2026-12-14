package service

import (
	"testing"
)

// The macOS daemon's log is the operator's Library/Logs file: launchd would otherwise discard its output
// and a stuck daemon would leave nothing to read. (The rendered StandardOutPath assertion is gone with the
// launchd renderer.)
func TestDaemonLogsToTheUsersLibraryLogs(t *testing.T) {
	if got := DaemonLogPath("/Users/t"); got != "/Users/t/Library/Logs/Paperboat/paperboatd.log" {
		t.Fatalf("daemon log path = %s, want the operator's Library/Logs paperboatd.log", got)
	}
}
