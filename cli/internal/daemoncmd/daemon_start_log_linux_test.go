package daemoncmd

import "testing"

func TestDaemonStartLogIsPerAccount(t *testing.T) {
	if daemonStartLogPath("/tmp", 0) == daemonStartLogPath("/tmp", 1000) {
		t.Fatal("two accounts share one owner-only log")
	}
	if got := daemonStartLogPath("/tmp", 1000); got != "/tmp/paperboat-daemon-1000.log" {
		t.Fatalf("log = %q", got)
	}
}
