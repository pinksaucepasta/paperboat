// Package parts is what pbh runs beside the server on one machine: the database, the file storage, the console, the
// admin panel. Each part implements Part and is listed in the program's table; pbh apply runs them in installation.Parts
// order, before the server for what the server needs.
package parts

import (
	"context"
	"io"

	"github.com/pinksaucepasta/paperboat/helper/internal/settings"
)

// Machine is what a part knows about where it runs.
type Machine struct {
	StateDir string                            // pbh's own folder; a part keeps its files in one folder below it
	Domain   string                            // PAPERBOAT_DOMAIN
	Settings *settings.File                    // the settings file
	Image    func(name string) (string, error) // the image of this release named name, by exact content
}

// Part is one of them.
type Part interface {
	// Apply installs or changes the part to match the settings and returns when it answers. Running it again without a
	// change does nothing. forServer are settings the server gets from it (PAPERBOAT_DATABASE_DSN), never written to the file.
	Apply(ctx context.Context, m Machine, out io.Writer) (forServer map[string]string, err error)
	// Remove stops the part and takes it off the machine; its data stays unless removeData.
	Remove(ctx context.Context, m Machine, removeData bool, out io.Writer) error
}
