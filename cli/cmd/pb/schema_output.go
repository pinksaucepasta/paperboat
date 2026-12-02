package main

import (
	"io"

	"github.com/pinksaucepasta/paperboat/cli/internal/buildinfo"
	"github.com/pinksaucepasta/paperboat/shared/schemagen"
)

// writeSchema prints one of the file schemas built into pb with the $id of this pb's release, the
// same bytes the release publishes and the server of that release serves.
func writeSchema(w io.Writer, schema []byte, name string) error {
	stamped, err := schemagen.Release(schema, name, buildinfo.Version)
	if err != nil {
		return err
	}
	_, err = w.Write(stamped)
	return err
}
