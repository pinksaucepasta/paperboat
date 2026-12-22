//go:build darwin

package machineservices

import (
	"context"
	"os/exec"
	"time"
)

// listenerNames asks lsof once for every listener this user may see; ListenerOwner has no macOS answer.
func listenerNames(ctx context.Context, _ []uint16) map[uint16]string {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	output := boundedBuffer{limit: maximumSnapshotBytes}
	command := exec.CommandContext(ctx, "/usr/sbin/lsof", "-nP", "-iTCP", "-sTCP:LISTEN", "-Fcn")
	command.Stdout = &output
	_ = command.Run() // exit 1 with partial output is normal: other users' processes stay unnamed
	return parseLsofNames(output.Bytes())
}
