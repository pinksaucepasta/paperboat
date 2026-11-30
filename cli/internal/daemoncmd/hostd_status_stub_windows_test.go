//go:build windows

package daemoncmd

import "testing"

// Windows asks only the stubbed service manager.
func stubDaemonStatus(*testing.T) {}
