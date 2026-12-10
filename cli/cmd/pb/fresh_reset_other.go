//go:build !windows

package main

import (
	"errors"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/endpointbinary"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

func existingFreshEnrollmentExecutable() (string, error) {
	path, err := endpointbinary.CLI("/usr/local/bin/pb")
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if _, err := installsource.Inspect(path, "resume", installsource.Custom); err != nil {
		return "", err
	}
	return path, nil
}
