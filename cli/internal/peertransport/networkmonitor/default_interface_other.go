//go:build !android

package networkmonitor

// SetDefaultInterface is Android's (default_interface_android.go); every other system reads its own route table.
func SetDefaultInterface(string) {}
