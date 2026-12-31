//go:build windows

package telemetry

import (
	"io/fs"

	"github.com/pinksaucepasta/paperboat/cli/internal/windowssecurity"
)

// telemetryFilePrivate is the test-only check for the sink's file permissions: the sink
// applies a protected DACL for the current user.
func telemetryFilePrivate(path string, _ fs.FileInfo) bool {
	want, err := telemetrySecurityDescriptor()
	if err != nil {
		return false
	}
	return windowssecurity.ProtectedDACLMatches(path, want.String())
}
