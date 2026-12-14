//go:build !windows

package windowsbuild

// RefuseUnsupportedWindows refuses nothing outside Windows.
func RefuseUnsupportedWindows() error { return nil }
