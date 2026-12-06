//go:build !windows

package inbox

// secureInboxPath has nothing to add off Windows: EnsurePath already narrowed the mode where it could.
func secureInboxPath(string) error { return nil }
