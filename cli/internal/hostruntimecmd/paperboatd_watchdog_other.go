//go:build !(darwin || linux)

package hostruntimecmd

// Windows has no systemd watchdog.
func newWatchdogNotifier() (watchdogNotifier, error) { return nil, nil }
