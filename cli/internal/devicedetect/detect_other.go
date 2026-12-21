//go:build !linux && !darwin && !windows

package devicedetect

func detect() string { return "" }
