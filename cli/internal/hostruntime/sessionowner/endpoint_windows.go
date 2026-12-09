//go:build windows

package sessionowner

import "os"

// PrepareNativeEndpoint on Windows creates the protected named pipe when its native owner starts; there
// is no filesystem directory to recreate after retirement.
func PrepareNativeEndpoint(d Descriptor) error { return d.Validate() }

// endpointServing reports a named pipe that exists: a pipe lives only while its server process holds it.
func endpointServing(path string) bool {
	_, err := os.Stat(path)
	return err == nil
}

// SessionsEndpoint is the named pipe of the sessions owner for generation (Descriptor.Validate requires it).
func SessionsEndpoint(generation string) string { return pipeEndpoint(SessionsInstance, generation) }
