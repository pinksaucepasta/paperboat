package daemoncmd

import (
	"time"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostdproto"
)

// installedHostdOwnerClient reaches hostd inside this host child (pb daemon __host) with the capability token the
// host child holds in memory. Any other process (a pb command) has no hostd of its own to reach: os.ErrNotExist.
// TODO(l9-p4): pb service stop/start and pb status go through the admin socket (online/offline, status).
func installedHostdOwnerClient(timeout time.Duration) (hostdproto.WorkerControlClient, error) {
	socket, token, err := currentHostChildHostd()
	if err != nil {
		return nil, err
	}
	sid, err := hostdOwnerSID()
	if err != nil {
		return nil, err
	}
	return hostdproto.NewClient(socket, token, timeout, sid)
}
