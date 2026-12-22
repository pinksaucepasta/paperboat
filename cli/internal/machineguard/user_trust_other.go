//go:build !linux

package machineguard

// Only a Linux container runs Paperboat without root.
func CABundleEnvironment() []string { return nil }
func userModeCABundle() string      { return "" }
