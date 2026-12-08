//go:build !linux

package hostruntimecmd

func purgeForegroundLayout() error { return nil }

// ForegroundBinaryLeft returns "": only Linux containers run pb from /usr/local/bin without systemd.
func ForegroundBinaryLeft() string { return "" }
