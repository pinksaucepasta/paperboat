package statedir

import "os"

// UserOverride returns the environment variable name for a process that is neither root nor an elevated Windows
// administrator, and "" otherwise. Tests and a login user's own tools may point config or runtime state elsewhere
// with it; paperboatd and `sudo pb ...` never take a state location from the environment.
func UserOverride(name string) string {
	if Privileged() {
		return ""
	}
	return os.Getenv(name)
}
