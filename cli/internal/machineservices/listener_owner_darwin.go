//go:build darwin

package machineservices

// listenerOwner has no cheap implementation on macOS: the pcb list reports a socket's UID, not its pid, and spawning
// lsof is too slow and racy for a doctor check. Callers print "another program is using port 80 (process unknown on
// macOS)".
func listenerOwner(uint16) (string, int, bool) { return "", 0, false }
