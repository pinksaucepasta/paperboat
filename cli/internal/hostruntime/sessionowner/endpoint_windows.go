//go:build windows

package sessionowner

// PrepareNativeEndpoint on Windows creates the protected named pipe when its native owner starts; there
// is no filesystem directory to recreate after retirement.
func PrepareNativeEndpoint(d Descriptor) error { return d.Validate() }

// SessionsEndpoint is the named pipe of the sessions owner for generation (Descriptor.Validate requires it).
func SessionsEndpoint(generation string) string { return pipeEndpoint(SessionsInstance, generation) }
