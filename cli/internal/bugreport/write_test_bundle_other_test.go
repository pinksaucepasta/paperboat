//go:build !windows

package bugreport

import "os"

// writeTestBundle is a test-only helper (restored as a _test.go file: the
// dead-code pass deleted the non-_test.go copy because -test=false).
func writeTestBundle(path string, content []byte) error {
	return os.WriteFile(path, content, 0o600)
}
