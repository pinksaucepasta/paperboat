//go:build windows

package statedir

// BecomeLoginUser does nothing on Windows: files an elevated CLI creates under user\ inherit the login user's ACE.
func BecomeLoginUser() error { return nil }
