//go:build !windows

package daemoncmd

// hostdOwnerSID stands in for the Windows-only helper so the shared host-child layout test compiles; it is never called off Windows.
func hostdOwnerSID() (string, error) { return "", nil }
