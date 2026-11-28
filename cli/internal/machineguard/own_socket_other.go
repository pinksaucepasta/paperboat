//go:build !darwin

package machineguard

// Only macOS filters the socket list by the reading process (own_socket_darwin.go).
func ownProcessHasSocket(socketTuple) bool { return false }
