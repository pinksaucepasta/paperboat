package daemoncmd

import "testing"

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
