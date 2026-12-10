package main

import (
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

// serviceInstalled reports whether paperboatd is installed. The CLI never inspects or controls the unit itself;
// paperboatd does (admin socket). A variable for tests.
var serviceInstalled = statedir.Installed

// requireInstalled fails with the install hint when paperboatd is not installed.
func requireInstalled() error {
	installed, err := serviceInstalled()
	if err == nil && !installed {
		return localdaemon.ErrServiceNotInstalled
	}
	return err
}
