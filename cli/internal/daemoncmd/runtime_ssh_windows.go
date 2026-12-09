//go:build windows

package daemoncmd

import (
	"context"
	"errors"
)

// runWindowsSSHGeneration: per-release PaperboatSshd generations are gone (one PaperboatSshd, P6).
// TODO(l9-p3): drop the __runtime-ssh registration in main.go.
func runWindowsSSHGeneration(context.Context, string) error {
	return errors.New("Paperboat runs one PaperboatSshd; per-release SSH generations were removed")
}
