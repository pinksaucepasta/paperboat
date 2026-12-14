//go:build !windows

package telemetry

import "io/fs"

// telemetryFilePrivate is the test-only check copied from the deleted
// production helper of the same name (file_security_other.go): the sink
// chmods its file to 0o600.
func telemetryFilePrivate(_ string, info fs.FileInfo) bool {
	return info != nil && info.Mode().Perm() == 0o600
}
