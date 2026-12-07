package daemonrpc

import (
	"os"
	"path/filepath"
	"testing"
)

// The daemon is a system service: neither root's nor the operator's socket follows a login session.
func TestDaemonSocketIgnoresTheLoginSession(t *testing.T) {
	for uid, name := range map[int]string{0: "paperboat-0", 1000: "paperboat-1000"} {
		t.Setenv("XDG_RUNTIME_DIR", "/run/user/"+name)
		if got, want := unixSocketAddress(uid), filepath.Join(os.TempDir(), name, "daemon.sock"); got != want {
			t.Fatalf("uid %d socket = %q, want %q", uid, got, want)
		}
	}
}
