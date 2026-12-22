//go:build !linux && !windows

package ownerpath

func containerMount(string) bool { return false }
