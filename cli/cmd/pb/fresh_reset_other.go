//go:build !windows

package main

import (
	"errors"
	"os"

	"github.com/pinksaucepasta/paperboat/cli/internal/endpointbinary"
	"github.com/pinksaucepasta/paperboat/cli/internal/hostruntime/installsource"
)

// installedCLIPath is the installed CLI fresh enrollment resumes; a var so tests can fixture it.
var installedCLIPath = "/usr/local/bin/pb"

func existingFreshEnrollmentExecutable() (string, error) {
	path, err := endpointbinary.CLI(installedCLIPath)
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
