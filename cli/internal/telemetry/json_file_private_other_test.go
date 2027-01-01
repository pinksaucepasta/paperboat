//go:build !windows

package telemetry

import "io/fs"

// telemetryFilePrivate is the test-only check for the sink's file permissions: the sink
// chmods its file to 0o600.
func telemetryFilePrivate(_ string, info fs.FileInfo) bool {
	return info != nil && info.Mode().Perm() == 0o600
}
