//go:build darwin || linux || windows

package hostruntimecmd

import "errors"

// Nonzero exits on purpose: the service manager restarts hostd in the mode the owner asked for
// (owner_switch.go in hostdproto). A clean exit would leave the service down until an elevated start.
var (
	errHostdOwnerStopped = errors.New("hostd stopped by its owner (pb service stop); restarting parked")
	errHostdOwnerStarted = errors.New("hostd started by its owner (pb service start); restarting to serve")
)

// isHostdOwnerSwitch reports an exit that is only the owner's mode switch (nothing else failed, not joined with
// a failed re-exec), which exits with service.WorkloadRestartExitCode.
func isHostdOwnerSwitch(err error) bool {
	return err == errHostdOwnerStopped || err == errHostdOwnerStarted
}

func signalOwnerChange(changed chan struct{}) {
	select {
	case changed <- struct{}{}:
	default:
	}
}
