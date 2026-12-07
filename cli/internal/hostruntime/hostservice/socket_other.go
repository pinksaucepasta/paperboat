//go:build !windows

package hostservice

import "runtime"

// DefaultSocketPath is the root host service's control socket; hostd and pb doctor dial it as the operator account.
func DefaultSocketPath() string { return SocketPath(runtime.GOOS) }

// SocketPath is the one root host service's control socket. On macOS it sits in the run root the installer makes
// once (service.darwinRunRoot), which boot does not clear; on Linux it is in the unit's own RuntimeDirectory.
func SocketPath(platform string) string {
	if platform == "darwin" {
		return "/Library/Application Support/Paperboat/run/paperboat-host/host-service.sock"
	}
	return "/var/run/paperboat/host-service.sock"
}
