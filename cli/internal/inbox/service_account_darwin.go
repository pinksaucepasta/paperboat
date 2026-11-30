//go:build darwin

package inbox

func isServiceAccountUID(uint32) bool { return false }
