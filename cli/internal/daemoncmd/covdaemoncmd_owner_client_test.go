package daemoncmd

import (
	"bytes"
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
)

// covDaemonCmdSetHostChildEndpoint puts the given endpoint in the host child's in-memory slot for the test and
// restores the previous one after.
func covDaemonCmdSetHostChildEndpoint(t *testing.T, socket string, token []byte) {
	t.Helper()
	hostChildEndpoint.Lock()
	oldSocket, oldToken := hostChildEndpoint.socket, append([]byte(nil), hostChildEndpoint.token...)
	hostChildEndpoint.socket, hostChildEndpoint.token = socket, append([]byte(nil), token...)
	hostChildEndpoint.Unlock()
	t.Cleanup(func() {
		hostChildEndpoint.Lock()
		hostChildEndpoint.socket, hostChildEndpoint.token = oldSocket, oldToken
		hostChildEndpoint.Unlock()
	})
}

// covDaemonCmdOwnerSocket is a hostd socket in the form this platform's client accepts: an absolute unix path, or a
// `\\.\pipe\` name on Windows.
func covDaemonCmdOwnerSocket(t *testing.T) string {
	t.Helper()
	if runtime.GOOS == "windows" {
		return `\\.\pipe\paperboat-covdaemoncmd-owner-test`
	}
	return filepath.Join(t.TempDir(), "hostd.sock")
}

// installedHostdOwnerClient reaches hostd only inside the host child: with no endpoint in memory (any other pb
// process) it answers os.ErrNotExist; with the endpoint it hands socket, token and timeout to hostdproto.NewClient,
// which refuses a token that is not 32 bytes, a socket in the wrong form and an out-of-bounds timeout.
func TestCovDaemonCmdInstalledHostdOwnerClient(t *testing.T) {
	validSocket := covDaemonCmdOwnerSocket(t)
	badSocket := "hostd.sock"
	if runtime.GOOS == "windows" {
		badSocket = "paperboat-covdaemoncmd-owner-test"
	}
	token32 := bytes.Repeat([]byte{7}, 32)
	for _, test := range []struct {
		name    string
		socket  string
		token   []byte
		timeout time.Duration
		wantErr error
	}{
		{"outside the host child there is no endpoint", "", nil, time.Second, os.ErrNotExist},
		{"a 32-byte token builds a client", validSocket, token32, time.Second, nil},
		{"a short token is refused", validSocket, token32[:31], time.Second, hostdproto.ErrSocketConfig},
		{"a missing token is refused", validSocket, nil, time.Second, hostdproto.ErrSocketConfig},
		{"a socket in the wrong form is refused", badSocket, token32, time.Second, hostdproto.ErrSocketConfig},
		{"a timeout below the bound is refused", validSocket, token32, time.Millisecond, hostdproto.ErrSocketConfig},
	} {
		t.Run(test.name, func(t *testing.T) {
			covDaemonCmdSetHostChildEndpoint(t, test.socket, test.token)
			client, err := installedHostdOwnerClient(test.timeout)
			if test.wantErr != nil {
				// The error is the refusal; callers check it before the client (a failed NewClient is a typed nil).
				if !errors.Is(err, test.wantErr) {
					t.Fatalf("client=%v err=%v, want %v", client, err, test.wantErr)
				}
				return
			}
			if err != nil || client == nil {
				t.Fatalf("client=%v err=%v, want a client", client, err)
			}
		})
	}
}
