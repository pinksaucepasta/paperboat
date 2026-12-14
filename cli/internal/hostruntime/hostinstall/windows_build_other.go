//go:build !windows

package hostinstall

// RefuseUnsupportedWindows refuses nothing outside Windows.
func RefuseUnsupportedWindows() error { return nil }
