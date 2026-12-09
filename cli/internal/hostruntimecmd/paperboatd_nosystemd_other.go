//go:build !linux

package hostruntimecmd

// NoSystemd is false off Linux: macOS and Windows always have their service manager.
var NoSystemd = func() bool { return false }
