//go:build linux || darwin

package statedir

import "os"

// Privileged reports a root process.
func Privileged() bool { return os.Geteuid() == 0 }
