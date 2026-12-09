//go:build !linux

package hostruntimecmd

// ForegroundBinaryLeft returns "": only Linux containers run pb from /usr/local/bin without systemd.
func ForegroundBinaryLeft() string { return "" }
