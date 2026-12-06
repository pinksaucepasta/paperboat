//go:build !linux && !darwin

package config

// CredentialStoreAvailable reports whether the native credential store is
// available. Non-Linux platforms use a native credential backend whose availability is
// handled by the backend itself. Linux is the only platform with a common
// headless-session failure that can be detected before bootstrap writes state.
func CredentialStoreAvailable() bool { return true }

// CredentialStoreLocked is Linux-only: other platforms report their keychain failures directly.
func CredentialStoreLocked() bool { return false }
