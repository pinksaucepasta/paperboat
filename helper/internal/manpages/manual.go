// Package manpages carries pbh's man pages inside the pbh binary: pbh install and pbh apply write them to the system man
// directory (as root), pbh uninstall removes what it owns, and pbh update refreshes them through the install it runs.
package manpages

import (
	"embed"
	"fmt"

	"github.com/pinksaucepasta/paperboat/shared/clidocs/maninstall"
)

//go:embed man/man1/*.1
var manuals embed.FS

var pages = maninstall.Set{Program: "pbh", Pages: manuals}

// Install writes this binary's man pages to a man root (not its man1 subdirectory).
func Install(directory string) error {
	if err := pages.Install(directory); err != nil {
		return fmt.Errorf("manual installation did not finish; some pages may already be installed: %w", err)
	}
	return nil
}

// Remove removes the pages Install wrote and nothing else.
func Remove(directory string) error {
	if err := pages.Remove(directory); err != nil {
		return fmt.Errorf("owned manual removal did not finish: %w", err)
	}
	return nil
}
