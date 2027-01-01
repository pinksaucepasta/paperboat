//go:build !linux

package machineguard

// CABundleEnvironment is empty here: only a Linux container runs Paperboat without root.
func CABundleEnvironment() []string { return nil }
func userModeCABundle() string      { return "" }

// UnopenedBrowsers is empty here: browsers read the system's list.
func UnopenedBrowsers() []string { return nil }
