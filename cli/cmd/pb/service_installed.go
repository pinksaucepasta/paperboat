package main

import (
	"errors"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/statedir"
	"github.com/pinksaucepasta/paperboat/cli/internal/localdaemon"
)

// serviceInstalled reports whether paperboatd is installed: its root-owned install record exists. The CLI never
// inspects or controls the unit itself; paperboatd does (admin socket). A variable for tests.
var serviceInstalled = func() (bool, error) {
	_, err := statedir.ReadInstall()
	if errors.Is(err, statedir.ErrNotInstalled) {
		return false, nil
	}
	return err == nil, err
}

// requireInstalled fails with the install hint when paperboatd is not installed.
func requireInstalled() error {
	installed, err := serviceInstalled()
	if err == nil && !installed {
		return localdaemon.ErrSystemServiceMissing
	}
	return err
}
