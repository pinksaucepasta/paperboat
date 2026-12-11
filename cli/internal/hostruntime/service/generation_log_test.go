package service

import (
	"strings"
	"testing"
)

// The macOS daemon had no StandardOutPath, so launchd discarded its output and a stuck daemon left nothing to read.
func TestDaemonLogsToTheUsersLibraryLogs(t *testing.T) {
	body, err := renderLaunchd(Config{Platform: "darwin", Kind: DaemonKind, ConfigRoot: "/Users/t", Executable: "/usr/local/bin/pb", User: "t", Group: "staff", Arguments: []string{"daemon"}})
	if err != nil {
		t.Fatal(err)
	}
	system, err := renderLaunchd(Config{Platform: "darwin", Kind: DaemonKind, ConfigRoot: "/", Executable: "/usr/local/bin/pb", User: "t", Group: "staff", Arguments: []string{"daemon"}, Environment: map[string]string{"HOME": "/Users/t"}})
	if err != nil || strings.Count(string(system), "<string>/Users/t/Library/Logs/Paperboat/paperboatd.log</string>") != 2 {
		t.Fatalf("the system declaration does not log to the operator's home: %v\n%s", err, system)
	}
	want := "<string>/Users/t/Library/Logs/Paperboat/paperboatd.log</string>"
	if strings.Count(string(body), want) != 2 || DaemonLogPath("/Users/t") != "/Users/t/Library/Logs/Paperboat/paperboatd.log" {
		t.Fatalf("stdout and stderr do not both go to %s:\n%s", want, body)
	}
}
