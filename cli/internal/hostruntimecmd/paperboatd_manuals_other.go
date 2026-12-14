//go:build !(darwin || linux)

package hostruntimecmd

// Windows installs no manual pages.
func installManuals() error { return nil }
