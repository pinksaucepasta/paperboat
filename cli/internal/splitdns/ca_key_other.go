//go:build !windows

package splitdns

// The key's folder is readable by root (on a phone, by the app) only.
func sealCAKey(key []byte) ([]byte, error) { return key, nil }
func openCAKey(key []byte) ([]byte, error) { return key, nil }
