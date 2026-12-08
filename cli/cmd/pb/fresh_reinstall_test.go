package main

import (
	"errors"
	"fmt"
	"testing"

	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntimecmd"
)

// pb login --fresh as a non-root container user without sudo: the system copy cannot be written, but the sign-in
// goes on with the running pb, as pairing does. Any other reinstall failure still stops --fresh.
func TestFreshLoginGoesOnWithoutTheSystemCopy(t *testing.T) {
	notWritable := fmt.Errorf("installing pb to /usr/local/bin/pb: %w: %w", hostruntimecmd.ErrSystemCommandNotWritable, errors.New("permission denied"))
	if freshReinstallFatal(true, notWritable) {
		t.Fatal("an unwritable system command directory stopped login --fresh")
	}
	if !freshReinstallFatal(true, errors.New("verify running pb: signature mismatch")) {
		t.Fatal("a failed verification did not stop login --fresh")
	}
	if freshReinstallFatal(false, errors.New("anything")) {
		t.Fatal("a re-add stopped on a reinstall failure")
	}
}
