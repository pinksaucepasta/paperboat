//go:build darwin || linux

package hostruntimecmd

import "github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/hostinstall"

// installManuals writes the running release's manual pages. An update restarts paperboatd into the new binary (the
// old release's pages would be wrong), so every root start refreshes them (install_unix.go installSystemManuals).
func installManuals() error { return installSystemManuals(hostinstall.ManualDirectory) }
