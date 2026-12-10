//go:build windows

package hostruntimecmd

import (
	"context"
	"errors"
	"io"
)

// runProduction is `pb daemon run`: on Windows paperboatd is the Paperboat service, not a foreground command.
func runProduction(context.Context, io.Writer) error {
	return errors.New("pb daemon run is not available on Windows: the Paperboat service runs paperboatd")
}
