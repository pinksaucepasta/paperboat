//go:build !windows

package hostinstall

// The Windows account sweep decides ownership from observed names and paths.
// These rules are pure so every platform can unit-test them; the SCM, process
// and registry reads that feed them live in purge_sweep_windows.go.

type windowsProcessEntry struct{ id, parent uint32 }
