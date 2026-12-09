//go:build windows

package statedir

import "os"

// checkTrusted on Windows relies on the root/ ACL (SYSTEM + Administrators only) that Ensure sets; W3 adds an
// owner check here.
func checkTrusted(path string, info os.FileInfo) error { return nil }
