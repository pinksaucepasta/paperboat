//go:build !linux && !darwin && !windows

package privatetunnelproxy

// Paperboat runs on Linux, macOS and Windows only; this lets the package build elsewhere.
func platformOwnSID() string { return "" }

func peerRefusalReason(error) string { return refusalLookupFailed }
