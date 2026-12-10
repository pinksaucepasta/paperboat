package localapi

import (
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/usermode"
)

// peerIsRoot reports paperboatd as the caller: root on Unix, SYSTEM on Windows; in user mode (no root on the machine)
// the service is this same account.
func peerIsRoot(peer Peer) bool {
	if peer.SID != "" {
		return peer.SID == "S-1-5-18"
	}
	return peer.UID == 0 || usermode.Enabled() && peer.UID == os.Geteuid()
}
