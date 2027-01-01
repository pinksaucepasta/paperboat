package main

import (
	"fmt"
	"io"

	"github.com/pinksaucepasta/paperboat/helper/internal/manpages"
)

// manualDirectory is the system man root pb's manuals go to as well
// (cli's hostinstall.ManualDirectory); pbh's pages sit beside them.
const manualDirectory = "/usr/local/share/man"

// installManuals writes this binary's manuals, best effort, as pb install
// does: a failure is said once and never stops the install.
func installManuals(out io.Writer) {
	if err := manpages.Install(manualDirectory); err != nil {
		fmt.Fprintf(out, "Paperboat is installed, but its manuals could not be installed: %s\n", err)
	}
}
